package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

const maxTimelapseBytes int64 = 128 * 1024 * 1024

var (
	vodRegion      = regexp.MustCompile(`^[a-z]{2}-[a-z0-9-]{2,40}$`)
	ossBucket      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
	errVideoUpload = errors.New("Cloud timelapse upload failed")
)

type timelapseUploads struct {
	storage       *transferStorage
	cfg           registration.Config
	stateOwner    string
	local, cloud  *http.Client
	logger        *slog.Logger
	mu            sync.Mutex
	records       map[string]string
	previews      map[string]cloudPreview
	previewDone   chan struct{}
	previewQueue  []previewJob
	previewCancel context.CancelFunc
	done          chan struct{}
	activeClip    string
	cancel        context.CancelFunc
}

func newTimelapseUploads(cfg registration.Config, token string, local *http.Client, logger *slog.Logger) *timelapseUploads {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = dialPublicDownload
	owner := sha256.Sum256([]byte("creality-media-state\x00" + cfg.Cloud.Region + "\x00" + token))
	u := &timelapseUploads{cfg: cfg, stateOwner: hex.EncodeToString(owner[:]), local: local, logger: logger, records: make(map[string]string), previews: make(map[string]cloudPreview), cloud: &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	if file, err := os.Open(filepath.Join(cfg.StateDir, "timelapse-uploads.json")); err == nil {
		data, err := io.ReadAll(io.LimitReader(file, 64*1024+1))
		file.Close()
		var saved map[string]string
		if err == nil && len(data) <= 64*1024 && u.decodeState(data, &saved) {
			for id, value := range saved {
				if len(id) == 24 && videoID.MatchString(id) && videoID.MatchString(value) {
					u.records[id] = value
				}
			}
		}
	}
	var previews map[string]cloudPreview
	if file, err := os.Open(filepath.Join(cfg.StateDir, "timelapse-previews.json")); err == nil {
		const limit = 600 * 1024
		data, err := io.ReadAll(io.LimitReader(file, limit+1))
		file.Close()
		if err == nil && len(data) <= limit && u.decodeState(data, &previews) && len(previews) <= 128 {
			for id, preview := range previews {
				if len(id) == 24 && videoID.MatchString(id) && videoID.MatchString(preview.ID) && cloudPreviewURL(preview.URL) != nil {
					u.previews[id] = preview
				}
			}
		}
	}
	return u
}

func (u *timelapseUploads) record(id string) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.records[id]
}

func (u *timelapseUploads) submit(ctx context.Context, id, source, name string, size int64, token, device string) bool {
	if size <= 0 || size > maxTimelapseBytes {
		return false
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.records[id] != "" {
		return true
	}
	if !safeUploadText(token, 8192) || !videoID.MatchString(device) {
		return false
	}
	if u.done != nil {
		select {
		case <-u.done:
		default:
			return false
		}
	}
	if ctx.Err() != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	done := make(chan struct{})
	u.done, u.cancel, u.activeClip = done, cancel, id
	go func() {
		defer close(done)
		defer cancel()
		record, err := u.upload(ctx, source, name, size, token, device)
		if err != nil {
			if ctx.Err() == nil && u.logger != nil {
				u.logger.Warn("Cloud timelapse upload failed")
			}
			return
		}
		u.mu.Lock()
		defer u.mu.Unlock()
		if len(u.records) >= 128 {
			for key := range u.records {
				delete(u.records, key)
				break
			}
		}
		u.records[id] = record
		if u.logger != nil {
			u.logger.Info("Cloud timelapse upload completed")
		}
		if err := u.saveState("timelapse-uploads.json", u.records); err != nil && u.logger != nil {
			u.logger.Warn("Could not persist timelapse upload history")
		}
	}()
	return true
}

func (u *timelapseUploads) uploading(id string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.done == nil || u.activeClip != id {
		return false
	}
	select {
	case <-u.done:
		return false
	default:
		return true
	}
}

func (u *timelapseUploads) forget(id string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if _, exists := u.records[id]; exists {
		delete(u.records, id)
		if err := u.saveState("timelapse-uploads.json", u.records); err != nil && u.logger != nil {
			u.logger.Warn("Could not persist timelapse removal")
		}
	}
}

func (u *timelapseUploads) close() {
	u.mu.Lock()
	cancel, done := u.cancel, u.done
	previewCancel, previewDone := u.previewCancel, u.previewDone
	u.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	if previewCancel != nil {
		previewCancel()
		<-previewDone
	}
	u.cloud.CloseIdleConnections()
}

func (u *timelapseUploads) decodeState(data []byte, target any) bool {
	var state struct {
		Owner string
		Data  json.RawMessage
	}
	return json.Unmarshal(data, &state) == nil && state.Owner == u.stateOwner &&
		json.Unmarshal(state.Data, target) == nil
}

func (u *timelapseUploads) saveState(name string, value any) error {
	file, err := os.CreateTemp(u.cfg.StateDir, ".timelapse-history-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(struct {
		Owner string
		Data  any
	}{u.stateOwner, value})
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), filepath.Join(u.cfg.StateDir, name))
}

func safeUploadText(value string, limit int) bool {
	if value == "" || len(value) > limit {
		return false
	}
	for _, c := range value {
		if c < 33 || c > 126 {
			return false
		}
	}
	return true
}

type storageCredentials struct {
	AccessKeyID     string
	AccessKeySecret string
	SecurityToken   string
}

type uploadGrant struct {
	Code   *int
	Result struct {
		Enough json.RawMessage
		VOD    struct {
			storageCredentials
			RegionID string
		} `json:"vodCredential"`
		Options struct {
			Tags, UserData, WorkflowID json.RawMessage
		} `json:"createUploadVideoRequest"`
	}
}

func (u *timelapseUploads) upload(ctx context.Context, source, name string, size int64, token, device string) (string, error) {
	release, err := u.storage.reserve(u.cfg.TemporaryDir, size)
	if err != nil {
		return "", errVideoUpload
	}
	defer release()
	file, err := u.storage.create(u.cfg.TemporaryDir, "k2-timelapse-")
	if err != nil {
		return "", errVideoUpload
	}
	defer u.storage.remove(u.cfg.TemporaryDir, file)
	defer file.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return "", errVideoUpload
	}
	local := *u.local
	local.Timeout = 0
	local.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := local.Do(req)
	if err != nil {
		return "", errVideoUpload
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return "", errVideoUpload
	}
	hash := md5.New()
	count, copyErr := io.Copy(io.MultiWriter(file, hash), io.LimitReader(resp.Body, size+1))
	resp.Body.Close()
	if copyErr != nil || count != size {
		return "", errVideoUpload
	}
	digest := hash.Sum(nil)
	host := "api.crealitycloud.com"
	if u.cfg.Cloud.Region == "cn" {
		host = "api.crealitycloud.cn"
	}
	preflight, err := json.Marshal(map[string]any{
		"mac": u.cfg.Printer.MAC, "printId": "", "deviceName": device, "md5": hex.EncodeToString(digest),
		"manually": true, "name": name, "size": size,
	})
	if err != nil {
		return "", errVideoUpload
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodPost, "https://"+host+"/api/cxy/v2/device/preSubmitTimelapse", bytes.NewReader(preflight))
	if err != nil {
		return "", errVideoUpload
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header["__CXY_JWTOKEN_"] = []string{token}
	var grant uploadGrant
	if u.cloudJSON(req, &grant) != nil || grant.Code == nil || *grant.Code != 0 ||
		(string(grant.Result.Enough) != "true" && string(grant.Result.Enough) != "1") ||
		!vodRegion.MatchString(grant.Result.VOD.RegionID) {
		return "", errVideoUpload
	}
	options := grant.Result.Options
	var userData struct{ Extend struct{ ID string } }
	if json.Unmarshal([]byte(optionText(options.UserData)), &userData) != nil || !videoID.MatchString(userData.Extend.ID) {
		return "", errVideoUpload
	}
	address, auth, err := u.vodAddress(ctx, name, grant)
	if err != nil {
		return "", err
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return "", errVideoUpload
	}
	if err = u.putTimelapse(ctx, address, auth, file, size, digest); err != nil {
		return "", err
	}
	return userData.Extend.ID, nil
}

func optionText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var value string
	if json.Unmarshal(raw, &value) == nil {
		return value
	}
	var compact bytes.Buffer
	if json.Compact(&compact, raw) != nil {
		return ""
	}
	return compact.String()
}

func percentEncode(value string) string {
	return strings.ReplaceAll(url.QueryEscape(value), "+", "%20")
}

func signSHA1(key, value string) string {
	mac := hmac.New(sha1.New, []byte(key))
	mac.Write([]byte(value))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

type storageAddress struct{ Endpoint, Bucket, FileName string }

func (u *timelapseUploads) vodAddress(ctx context.Context, name string, grant uploadGrant) (storageAddress, storageCredentials, error) {
	var address storageAddress
	var auth storageCredentials
	vod := grant.Result.VOD
	if !safeUploadText(vod.AccessKeyID, 1024) || !safeUploadText(vod.AccessKeySecret, 1024) ||
		!safeUploadText(vod.SecurityToken, 8192) {
		return address, auth, errVideoUpload
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return address, auth, errVideoUpload
	}
	values := url.Values{
		"Action": {"CreateUploadVideo"}, "Version": {"2017-03-21"}, "Format": {"JSON"},
		"AccessKeyId": {vod.AccessKeyID}, "SecurityToken": {vod.SecurityToken},
		"SignatureMethod": {"HMAC-SHA1"}, "SignatureVersion": {"1.0"}, "SignatureNonce": {hex.EncodeToString(nonce[:])},
		"Timestamp": {time.Now().UTC().Format("2006-01-02T15:04:05Z")}, "FileName": {name}, "Title": {name},
	}
	for key, value := range map[string]json.RawMessage{"Tags": grant.Result.Options.Tags,
		"UserData": grant.Result.Options.UserData, "WorkflowId": grant.Result.Options.WorkflowID} {
		if text := optionText(value); text != "" {
			values.Set(key, text)
		}
	}
	canonical := strings.ReplaceAll(values.Encode(), "+", "%20")
	values.Set("Signature", signSHA1(vod.AccessKeySecret+"&", "POST&%2F&"+percentEncode(canonical)))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://vod."+vod.RegionID+".aliyuncs.com/", strings.NewReader(values.Encode()))
	if err != nil {
		return address, auth, errVideoUpload
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var reply struct{ UploadAddress, UploadAuth, VideoID string }
	if u.cloudJSON(req, &reply) != nil || !videoID.MatchString(reply.VideoID) {
		return address, auth, errVideoUpload
	}
	addressJSON, err1 := base64.StdEncoding.DecodeString(reply.UploadAddress)
	authJSON, err2 := base64.StdEncoding.DecodeString(reply.UploadAuth)
	if err1 != nil || err2 != nil || json.Unmarshal(addressJSON, &address) != nil || json.Unmarshal(authJSON, &auth) != nil {
		return address, auth, errVideoUpload
	}
	return address, auth, nil
}

func (u *timelapseUploads) putTimelapse(ctx context.Context, address storageAddress, auth storageCredentials, file io.Reader, size int64, digest []byte) error {
	endpoint := address.Endpoint
	if !strings.Contains(endpoint, "://") {
		endpoint = "https://" + endpoint
	}
	target, err := url.Parse(endpoint)
	if err != nil || target.Scheme != "https" || target.User != nil || !strings.HasSuffix(target.Hostname(), ".aliyuncs.com") ||
		target.Port() != "" || (target.Path != "" && target.Path != "/") || target.RawQuery != "" || target.Fragment != "" ||
		!ossBucket.MatchString(address.Bucket) || !relativeFile(address.FileName) ||
		!safeUploadText(auth.AccessKeyID, 1024) || !safeUploadText(auth.AccessKeySecret, 1024) ||
		!safeUploadText(auth.SecurityToken, 8192) {
		return errVideoUpload
	}
	target.Host = address.Bucket + "." + target.Host
	target.Path = "/" + address.FileName
	segments := strings.Split(address.FileName, "/")
	for i, segment := range segments {
		segments[i] = percentEncode(segment)
	}
	target.RawPath = "/" + strings.Join(segments, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target.String(), file)
	if err != nil {
		return errVideoUpload
	}
	req.ContentLength = size
	date := time.Now().UTC().Format(http.TimeFormat)
	contentMD5 := base64.StdEncoding.EncodeToString(digest)
	signature := signSHA1(auth.AccessKeySecret,
		"PUT\n"+contentMD5+"\nvideo/mp4\n"+date+"\nx-oss-security-token:"+auth.SecurityToken+
			"\n/"+address.Bucket+"/"+address.FileName)
	req.Header.Set("Content-Type", "video/mp4")
	req.Header.Set("Content-MD5", contentMD5)
	req.Header.Set("Date", date)
	req.Header.Set("x-oss-security-token", auth.SecurityToken)
	req.Header.Set("Authorization", "OSS "+auth.AccessKeyID+":"+signature)
	resp, err := u.cloud.Do(req)
	if err != nil {
		return errVideoUpload
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated, http.StatusNoContent:
		return nil
	default:
		return errVideoUpload
	}
}

func (u *timelapseUploads) cloudJSON(req *http.Request, target any) error {
	switch req.URL.Hostname() {
	case "api.crealitycloud.com", "api.crealitycloud.cn":
		req.Header.Set("User-Agent", registration.CloudUserAgent)
		req.Header.Set("Accept", "application/json")
	}
	resp, err := u.cloud.Do(req)
	if err != nil {
		return errVideoUpload
	}
	defer resp.Body.Close()
	const limit = 128 * 1024
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit || (resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated) || json.Unmarshal(body, target) != nil {
		return errVideoUpload
	}
	return nil
}
