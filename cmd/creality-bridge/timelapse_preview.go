package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"time"
)

type cloudPreview struct {
	ID, URL string
	retry   time.Time
}

type previewJob struct {
	ctx             context.Context
	id, name, token string
	load            func(context.Context) []byte
}

func (u *timelapseUploads) queuePreview(ctx context.Context, id, name, token string, load func(context.Context) []byte) cloudPreview {
	u.mu.Lock()
	defer u.mu.Unlock()
	cached := u.previews[id]
	if cached.URL != "" || time.Now().Before(cached.retry) || len(u.previewQueue) >= 16 ||
		!safeUploadText(token, 8192) || ctx.Err() != nil {
		return cached
	}
	for _, job := range u.previewQueue {
		if job.id == id && job.ctx.Err() == nil {
			return cached
		}
	}
	u.previewQueue = append(u.previewQueue, previewJob{ctx, id, name, token, load})
	if u.previewDone == nil {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		u.previewDone, u.previewCancel = done, cancel
		go u.runPreviews(ctx, done, cancel)
	}
	return cached
}

// previewForReply gives the hosted image a bounded chance to reach the first reply.
func (u *timelapseUploads) previewForReply(ctx, waitCtx context.Context, id, source, name, token string) cloudPreview {
	return u.previewForReplyWithLoader(ctx, waitCtx, id, name, token, u.localPreview(source))
}

func (u *timelapseUploads) previewForReplyWithLoader(ctx, waitCtx context.Context, id, name, token string, load func(context.Context) []byte) cloudPreview {
	preview := u.queuePreview(ctx, id, name, token, load)
	if preview.URL != "" || !safeUploadText(token, 8192) {
		return preview
	}
	u.mu.Lock()
	done := u.previewDone
	u.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-waitCtx.Done():
		}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.previews[id]
}

func (u *timelapseUploads) runPreviews(ctx context.Context, done chan struct{}, stop context.CancelFunc) {
	defer close(done)
	defer stop()
	u.mu.Lock()
	for len(u.previewQueue) > 0 && ctx.Err() == nil {
		job := u.previewQueue[0]
		u.mu.Unlock()
		var result cloudPreview
		if job.ctx.Err() == nil {
			requestCtx, cancel := context.WithTimeout(job.ctx, 15*time.Second)
			stopRequest := context.AfterFunc(ctx, cancel)
			result = u.uploadPreview(requestCtx, job.id, job.name, job.token, job.load)
			stopRequest()
			cancel()
		}
		u.mu.Lock()
		u.previewQueue[0] = previewJob{}
		u.previewQueue = u.previewQueue[1:]
		if ctx.Err() != nil {
			break
		}
		if result.URL == "" {
			if job.ctx.Err() != nil {
				continue
			}
			result.retry = time.Now().Add(time.Minute)
		}
		if len(u.previews) >= 128 {
			for key := range u.previews {
				delete(u.previews, key)
				break
			}
		}
		u.previews[job.id] = result
		if result.URL != "" {
			if err := u.saveState("timelapse-previews.json", u.previews); err != nil && u.logger != nil {
				u.logger.Warn("Could not persist timelapse previews")
			}
		}
	}
	u.previewQueue = nil
	u.previewDone, u.previewCancel = nil, nil
	u.mu.Unlock()
}

func (u *timelapseUploads) previewMatches(id, supplied string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return id == supplied || (supplied != "" && u.previews[id].ID == supplied)
}

const maxPreviewBytes = 2 * 1024 * 1024

func cloudPreviewPNG(data []byte) []byte {
	if len(data) > maxPreviewBytes {
		return nil
	}
	if bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
		return data
	}

	// Bound decoded memory before converting native timelapse JPEG covers.
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > 1<<20 {
		return nil
	}
	cover, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, cover); err != nil || encoded.Len() > maxPreviewBytes {
		return nil
	}
	return encoded.Bytes()
}

func (u *timelapseUploads) localPreview(source string) func(context.Context) []byte {
	return func(ctx context.Context) []byte {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
		if err != nil {
			return nil
		}
		local := *u.local
		local.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := local.Do(req)
		if err != nil {
			return nil
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.ContentLength > maxPreviewBytes {
			return nil
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxPreviewBytes+1))
		if err != nil {
			return nil
		}
		return data
	}
}

func (u *timelapseUploads) uploadPreview(ctx context.Context, id, name, token string, load func(context.Context) []byte) cloudPreview {
	data := cloudPreviewPNG(load(ctx))
	if len(data) == 0 {
		return cloudPreview{}
	}
	model := u.cfg.ModelCode()
	modelName := map[string]string{"F008": "K2 Plus", "F012": "K2 Pro", "F021": "K2"}[model]
	sum := md5.Sum(data)
	pathID := sha256.Sum256([]byte(name))
	body, err := json.Marshal(map[string]any{
		"printer":      map[string]any{"internalName": model, "name": modelName, "type": 1},
		"localPrintId": hex.EncodeToString(pathID[:12]), "fileName": name, "thumbnailMd5": hex.EncodeToString(sum[:]), "type": 1,
	})
	if err != nil {
		return cloudPreview{}
	}
	host := "api.crealitycloud.com"
	if u.cfg.Cloud.Region == "cn" {
		host = "api.crealitycloud.cn"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+host+"/api/cxy/v2/device/user/localPrint", bytes.NewReader(body))
	if err != nil {
		return cloudPreview{}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header["__CXY_JWTOKEN_"] = []string{token}
	var grant struct {
		Code   *int
		Result struct {
			ID           string
			UploadPolicy struct{ Host, Key, OSSAccessKeyId, Policy, Signature, Callback string }
		}
	}
	if u.cloudJSON(req, &grant) != nil || grant.Code == nil || *grant.Code != 0 || !videoID.MatchString(grant.Result.ID) {
		if u.logger != nil && ctx.Err() == nil {
			u.logger.Warn("Creality Cloud preview authorization failed")
		}
		return cloudPreview{}
	}
	policy := grant.Result.UploadPolicy
	target := cloudPreviewURL(policy.Host)
	if target == nil || (target.Path != "" && target.Path != "/") || !relativeFile(policy.Key) {
		return cloudPreview{}
	}
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	for name, value := range map[string]string{
		"key": policy.Key, "OSSAccessKeyId": policy.OSSAccessKeyId, "policy": policy.Policy,
		"Signature": policy.Signature, "callback": policy.Callback,
	} {
		if !safeUploadText(value, 64*1024) || writer.WriteField(name, value) != nil {
			return cloudPreview{}
		}
	}
	part, err := writer.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="file"; filename="preview.png"`},
		"Content-Type":        {"image/png"},
	})
	if err != nil {
		return cloudPreview{}
	}
	if _, err := part.Write(data); err != nil || writer.Close() != nil {
		return cloudPreview{}
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodPost, target.String(), &form)
	if err != nil {
		return cloudPreview{}
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := u.cloud.Do(req)
	if err != nil {
		return cloudPreview{}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return cloudPreview{}
	}
	target.Path = "/" + policy.Key
	target.RawPath = ""
	return cloudPreview{ID: grant.Result.ID, URL: target.String()}
}

func cloudPreviewURL(raw string) *url.URL {
	target, err := url.Parse(raw)
	if len(raw) > 4096 || err != nil || target.Scheme != "https" || !strings.HasSuffix(target.Hostname(), ".aliyuncs.com") ||
		target.User != nil || (target.Port() != "" && target.Port() != "443") || target.RawQuery != "" ||
		target.ForceQuery || target.Fragment != "" {
		return nil
	}
	return target
}
