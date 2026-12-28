package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"hash"
	"hash/crc64"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxPrintBytes int64 = 128 * 1024 * 1024

var errUploadFileInUse = errors.New("Moonraker refused upload: file currently in use")

var tkPrintFilename = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_. -]*\.gcode(?:\.gz)?$`)

type cloudTransfers struct {
	mu      sync.Mutex
	hosts   []string
	client  *http.Client
	backend *moonraker
	logger  *slog.Logger
	job     *cloudDownload
}

type cloudDownload struct {
	url         *url.URL
	assignments []printAssignment
	print       bool
	tk          bool
	progress    int
	done        chan struct{}
	cancel      context.CancelFunc
}

func newCloudTransfers(hosts []string, backend *moonraker, logger *slog.Logger) *cloudTransfers {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableCompression = true
	transport.DialContext = dialPublicDownload
	transfers := &cloudTransfers{hosts: hosts, backend: backend, logger: logger, client: &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	backend.transfers.Store(transfers)
	return transfers
}

func dialPublicDownload(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if !publicDownloadAddresses(addresses) {
		return nil, errors.New("download host did not resolve exclusively to public addresses")
	}
	dialer := net.Dialer{Timeout: 5 * time.Second}
	for _, address := range addresses {
		ip := address.Unmap()
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, errors.New("download host has no reachable public address")
}

var sharedCarrierNetwork = netip.MustParsePrefix("100.64.0.0/10")

func publicDownloadAddresses(addresses []netip.Addr) bool {
	if len(addresses) == 0 {
		return false
	}
	for _, address := range addresses {
		ip := address.Unmap()
		if !ip.IsGlobalUnicast() || ip.IsPrivate() || sharedCarrierNetwork.Contains(ip) {
			return false
		}
	}
	return true
}

func (t *cloudTransfers) admit(ctx context.Context, source string, print, tk bool, assignments []printAssignment) bool {
	u, err := url.Parse(source)
	if len(source) > 8192 || err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" ||
		(u.Port() != "" && u.Port() != "443") || !slices.Contains(t.hosts, u.Hostname()) {
		return false
	}
	t.backend.printCancelMu.Lock()
	defer t.backend.printCancelMu.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.job != nil {
		select {
		case <-t.job.done:
		default:
			return false
		}
	}
	if ctx.Err() != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	job := &cloudDownload{url: u, print: print, tk: tk, assignments: assignments, done: make(chan struct{}), cancel: cancel}
	t.job = job
	go func() {
		defer close(job.done)
		defer cancel()
		if err := t.transfer(ctx, job); err != nil {
			t.mu.Lock()
			// A failed or cancelled transfer must not leave a partial percentage
			// published as though the download were still running.
			job.progress = 0
			t.mu.Unlock()
			if ctx.Err() == nil && t.logger != nil {
				t.logger.Warn("Creality Cloud file transfer failed")
			}
		}
	}()
	return true
}

func (t *cloudTransfers) stop() {
	t.mu.Lock()
	job := t.job
	t.mu.Unlock()
	if job != nil && job.print {
		job.cancel()
		<-job.done
	}
}

func (t *cloudTransfers) resetSession() {
	t.mu.Lock()
	job := t.job
	t.mu.Unlock()
	if job != nil {
		job.cancel()
		<-job.done
		t.mu.Lock()
		if t.job == job {
			t.job = nil
		}
		t.mu.Unlock()
	}
}

func (t *cloudTransfers) close() {
	t.resetSession()
	t.backend.transfers.CompareAndSwap(t, nil)
	t.client.CloseIdleConnections()
}

func (t *cloudTransfers) downloadProgress() (int, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.job == nil {
		return 0, false
	}
	return t.job.progress, true
}

type measuredDownload struct {
	source          io.Reader
	received, total int64
	last            int
	notify          func(int)
}

func (d *measuredDownload) Read(buffer []byte) (int, error) {
	count, err := d.source.Read(buffer)
	d.received += int64(count)
	// Reserve 100 for a verified transfer that has reached Moonraker.
	if progress := min(99, int(d.received*100/d.total)); progress != d.last {
		d.last = progress
		d.notify(progress)
	}
	return count, err
}

type transferReader struct {
	ctx    context.Context
	source io.Reader
}

func (r transferReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.source.Read(buffer)
}

func (t *cloudTransfers) transfer(ctx context.Context, job *cloudDownload) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, job.url.String(), nil)
	if err != nil {
		return err
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength == 0 || resp.ContentLength > maxPrintBytes ||
		(resp.Header.Get("Content-Encoding") != "" && resp.Header.Get("Content-Encoding") != "identity") {
		return errors.New("unexpected or oversized Cloud file response")
	}
	checksums := resp.Header.Values("x-oss-hash-crc64ecma")
	dispositions := resp.Header.Values("Content-Disposition")
	if job.tk && resp.ContentLength < 0 {
		return errors.New("TK Cloud file response requires a bounded content length")
	}
	stockAttachment := !job.tk && (!job.print || resp.ContentLength < 0 || (len(checksums) > 0 && len(dispositions) > 0))
	name := path.Base(job.url.Path)
	urlName := strings.TrimSuffix(strings.ToLower(name), ".gz")
	if stockAttachment || path.Ext(urlName) != ".gcode" {
		if len(dispositions) != 1 {
			return errors.New("missing or ambiguous Cloud attachment filename")
		}
		disposition, params, err := mime.ParseMediaType(dispositions[0])
		if err != nil || disposition != "attachment" || params["filename"] == "" {
			return errors.New("missing Cloud attachment filename")
		}
		name = params["filename"]
	}
	if !relativeFile(name) || path.Base(name) != name || len(name) > 255 {
		return errors.New("invalid Cloud file name")
	}
	compressed := strings.EqualFold(path.Ext(name), ".gz")
	if compressed {
		name = name[:len(name)-3]
	}
	if !strings.EqualFold(path.Ext(name), ".gcode") {
		return errors.New("only G-code print files are supported")
	}
	var expected uint64
	if len(checksums) > 1 || (len(checksums) == 0 && stockAttachment) {
		return errors.New("missing or ambiguous Cloud checksum")
	}
	if len(checksums) == 1 {
		expected, err = strconv.ParseUint(checksums[0], 10, 64)
		if err != nil || strconv.FormatUint(expected, 10) != checksums[0] {
			return errors.New("invalid Cloud checksum")
		}
	}
	reservation := maxPrintBytes
	if resp.ContentLength > 0 {
		reservation = resp.ContentLength
	}
	if compressed {
		reservation += maxPrintBytes
	}
	release, err := t.backend.storage.reserve(t.backend.temporaryDirectory, reservation)
	if err != nil {
		return err
	}
	defer release()
	stage, err := t.backend.storage.create(t.backend.temporaryDirectory, "k2-cloud-payload-")
	if err != nil {
		return err
	}
	defer t.backend.storage.remove(t.backend.temporaryDirectory, stage)
	defer stage.Close()
	var source io.Reader = io.LimitReader(resp.Body, maxPrintBytes+1)
	if resp.ContentLength > 0 {
		source = &measuredDownload{source: io.LimitReader(resp.Body, resp.ContentLength+1), total: resp.ContentLength, notify: func(value int) {
			t.mu.Lock()
			job.progress = value
			t.mu.Unlock()
		}}
	}
	var destination io.Writer = stage
	var checksum hash.Hash64
	if len(checksums) == 1 {
		checksum = crc64.New(crc64.MakeTable(crc64.ECMA))
		destination = io.MultiWriter(stage, checksum)
	}
	written, err := io.Copy(destination, source)
	if err != nil || written == 0 || written > maxPrintBytes || (resp.ContentLength >= 0 && written != resp.ContentLength) ||
		(checksum != nil && checksum.Sum64() != expected) {
		return errors.New("Cloud file length or checksum differs")
	}
	if _, err := stage.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if compressed {
		decoded, err := t.backend.storage.create(t.backend.temporaryDirectory, "k2-cloud-gcode-")
		if err != nil {
			return err
		}
		defer t.backend.storage.remove(t.backend.temporaryDirectory, decoded)
		defer decoded.Close()
		reader, err := gzip.NewReader(stage)
		if err != nil {
			return err
		}
		defer reader.Close()
		written, err = io.Copy(decoded, io.LimitReader(transferReader{ctx: ctx, source: reader}, maxPrintBytes+1))
		if err != nil || written == 0 || written > maxPrintBytes {
			return errors.New("invalid or oversized gzip file")
		}
		if _, err = decoded.Seek(0, io.SeekStart); err != nil {
			return err
		}
		stage = decoded
	}
	// Reject known name collisions before handing off to Moonraker.
	catalog, err := t.backend.gcodeCatalog(ctx)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(catalog, func(file gcodeFile) bool { return file.Path == name }) {
		return errors.New("Cloud filename already exists")
	}
	if err := t.backend.uploadGcode(ctx, name, stage, written); err != nil {
		return err
	}
	if job.print {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := t.backend.startPrint(ctx, name, job.assignments, false); err != nil {
			return err
		}
	}
	t.mu.Lock()
	job.progress = 100
	t.mu.Unlock()
	return nil
}

func (m *moonraker) uploadGcode(ctx context.Context, name string, data io.Reader, size int64) error {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("root", "gcodes"); err != nil {
		return err
	}
	if _, err := writer.CreateFormFile("file", name); err != nil {
		return err
	}
	header := bytes.Clone(body.Bytes())
	body.Reset()
	if err := writer.Close(); err != nil {
		return err
	}
	footer := body.Bytes()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.baseURL+"/server/files/upload",
		io.MultiReader(bytes.NewReader(header), data, bytes.NewReader(footer)))
	if err != nil {
		return err
	}
	req.ContentLength = int64(len(header)+len(footer)) + size
	req.Header.Set("Content-Type", writer.FormDataContentType())
	client := *m.client
	client.Timeout = 0 // The transfer context sets the overall deadline.
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	const limit = 64 * 1024
	reply, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err == nil && len(reply) <= limit && resp.StatusCode == http.StatusForbidden && uploadFileInUse(reply) {
		return errUploadFileInUse
	}
	var response struct{ Item struct{ Path, Root string } }
	if err != nil || len(reply) > limit || resp.StatusCode < 200 || resp.StatusCode >= 300 ||
		json.Unmarshal(reply, &response) != nil || response.Item.Path != name || response.Item.Root != "gcodes" {
		return errors.New("Moonraker did not acknowledge the uploaded G-code")
	}
	return nil
}

// Moonraker rejects overwriting its loaded print before replacing the file.
// Its Tornado upload handler can put the precise reason in the final traceback
// line instead of the HTTP reason. Recognize only that known rejection, never
// expose upstream diagnostic text or turn unrelated authorization into an
// in-use error.
func uploadFileInUse(reply []byte) bool {
	var response struct {
		Error struct {
			Code               int
			Message, Traceback string
		}
	}
	if json.Unmarshal(reply, &response) != nil || response.Error.Code != http.StatusForbidden {
		return false
	}
	if response.Error.Message == "File is loaded, upload not permitted" {
		return true
	}
	if response.Error.Message != "Forbidden" {
		return false
	}
	traceback := strings.TrimSpace(response.Error.Traceback)
	lastLine := traceback[strings.LastIndexByte(traceback, '\n')+1:]
	return lastLine == "tornado.web.HTTPError: HTTP 403: Forbidden (File is loaded, upload not permitted)"
}

func validTKPrintURL(source string) bool {
	if len(source) == 0 || len(source) > 8192 || strings.ContainsAny(source, "#\\") ||
		strings.IndexFunc(source, func(c rune) bool { return c <= 32 || c >= 127 }) >= 0 {
		return false
	}
	location, err := url.Parse(source)
	if err != nil {
		return false
	}
	if _, err := url.QueryUnescape(location.RawQuery); err != nil {
		return false
	}
	name, err := url.PathUnescape(path.Base(location.EscapedPath()))
	return err == nil && !strings.HasSuffix(location.EscapedPath(), "/") && len(name) <= 255 && tkPrintFilename.MatchString(name)
}

func (d *rpcDispatcher) downloadRPC(ctx context.Context, params map[string]json.RawMessage) ([]byte, [][]byte) {
	if d.transfers == nil {
		return controlReply(false), nil
	}
	key := "print"
	if params[key] == nil {
		key = "sendFile"
	}
	print := key == "print"
	tk := print && (len(params) == 1 || (len(params) == 2 && params["printId"] != nil))
	var source string
	if json.Unmarshal(params[key], &source) != nil || (!print && len(params) != 1) {
		return controlReply(false), nil
	}
	var printID string
	var assignments []printAssignment
	if print {
		if tk && !validTKPrintURL(source) {
			return controlReply(false), nil
		}
		var ok bool
		printID, assignments, ok = printOptions(params, key, d.cfg.Printer.Controls.NativeCFS, false)
		if !ok {
			return controlReply(false), nil
		}
	}
	if !d.transfers.admit(ctx, source, print, tk, assignments) {
		return controlReply(false), nil
	}
	if !print || printID == "" {
		return controlReply(true), nil
	}
	// Signed source URLs stay out of status publications and logs.
	attrs, _ := json.Marshal(map[string]string{"printId": printID})
	return controlReply(true), [][]byte{attrs}
}
