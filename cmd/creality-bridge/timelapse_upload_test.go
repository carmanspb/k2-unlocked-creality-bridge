package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func TestTimelapseUploadPersistsCloudRecord(t *testing.T) {
	const clip = "fixture mp4"
	const root = "timelapse"
	file := gcodeFile{Path: "sample.mp4", Size: int64(len(clip)), Modified: 1, Permissions: "rw"}
	id := mediaRecordID(root, file)
	cfg := registration.Config{
		StateDir: t.TempDir(), Cloud: registration.CloudConfig{TimelapseUpload: true},
		Printer: registration.PrinterConfig{TimelapseRoot: root, MediaPort: 17128, MediaBaseURL: "http://media.invalid"},
	}
	reply := func(body string) *http.Response {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
	}
	local := &http.Client{Transport: downloadTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodGet && req.URL.Path == "/server/files/list" && req.URL.Query().Get("root") == root {
			data, _ := json.Marshal(map[string]any{"result": []gcodeFile{file}})
			return reply(string(data)), nil
		}
		if req.Method != http.MethodGet || (req.URL.Host != "printer.invalid" || req.URL.Path != "/server/files/timelapse/sample.mp4") {
			t.Errorf("unexpected media request: %s %s", req.Method, req.URL.Path)
		}
		return reply(clip), nil
	})}
	u := newTimelapseUploads(cfg, "fixture-registration-token", local, nil)
	u.cfg.TemporaryDir = t.TempDir()
	u.storage = testTransferStorage(t, u.cfg.TemporaryDir)
	defer u.close()
	var hosts []string
	storageAttempts := 0
	u.cloud.Transport = downloadTransport(func(req *http.Request) (*http.Response, error) {
		hosts = append(hosts, req.URL.Host)
		switch req.URL.Host {
		case "api.crealitycloud.com":
			if req.Header.Get("User-Agent") != registration.CloudUserAgent || req.Header.Get("Accept") != "application/json" {
				t.Error("Creality request is missing the media API headers")
			}
			var body struct {
				Name, PrintID, DeviceName, MD5 string
				Size                           int
				Manually                       bool
			}
			err := json.NewDecoder(req.Body).Decode(&body)
			if err != nil || req.Method != http.MethodPost || body.Name != "sample.mp4" || body.Size != len(clip) || !slices.Equal(req.Header["__CXY_JWTOKEN_"], []string{"test-token"}) ||
				body.PrintID != "" || body.DeviceName == "" || !body.Manually ||
				body.MD5 != fmt.Sprintf("%x", md5.Sum([]byte(clip))) {
				t.Error("invalid preflight request")
			}
			return reply(`{"code":0,"result":{"enough":true,"vodCredential":{"accessKeyId":"vod-id","accessKeySecret":"vod-secret","securityToken":"vod-token","regionId":"cn-shanghai"},"createUploadVideoRequest":{"userData":{"Extend": { "id": "cloud-record" }},"tags":["fixture", "timelapse"],"workflowId":"fixture-workflow"}}}`), nil
		case "vod.cn-shanghai.aliyuncs.com":
			if err := req.ParseForm(); err != nil || req.Form.Get("Action") != "CreateUploadVideo" ||
				req.Form.Get("FileName") != "sample.mp4" || req.Form.Get("Title") != "sample.mp4" ||
				req.Form.Get("UserData") != `{"Extend":{"id":"cloud-record"}}` ||
				req.Form.Get("Tags") != `["fixture","timelapse"]` || req.Form.Get("WorkflowId") != "fixture-workflow" {
				t.Error("invalid upload address request")
			}
			signature := req.Form.Get("Signature")
			req.Form.Del("Signature")
			input := "POST&%2F&" + url.QueryEscape(strings.ReplaceAll(req.Form.Encode(), "+", "%20"))
			if signature != signSHA1("vod-secret&", input) {
				t.Error("VOD signature does not authenticate the sent form")
			}
			address := base64.StdEncoding.EncodeToString([]byte(`{"Endpoint":"oss-cn-shanghai.aliyuncs.com","Bucket":"test-bucket","FileName":"folder/sample + lid.mp4"}`))
			auth := base64.StdEncoding.EncodeToString([]byte(`{"AccessKeyId":"oss-id","AccessKeySecret":"oss-secret","SecurityToken":"oss-token"}`))
			body, _ := json.Marshal(map[string]string{"UploadAddress": address, "UploadAuth": auth, "VideoId": "storage-id"})
			resp := reply(string(body))
			resp.StatusCode = http.StatusCreated
			return resp, nil
		case "test-bucket.oss-cn-shanghai.aliyuncs.com":
			body, err := io.ReadAll(req.Body)
			if err != nil || req.Method != http.MethodPut || req.URL.EscapedPath() != "/folder/sample%20%2B%20lid.mp4" || string(body) != clip ||
				req.ContentLength != int64(len(clip)) || req.Header.Get("Content-MD5") == "" ||
				!strings.HasPrefix(req.Header.Get("Authorization"), "OSS oss-id:") {
				t.Error("invalid storage request")
			}
			storageAttempts++
			resp := reply("")
			if storageAttempts == 1 {
				resp.StatusCode = http.StatusAccepted
			}
			return resp, nil
		default:
			t.Error("unexpected destination")
			return reply(""), nil
		}
	})
	backend := &moonraker{baseURL: "http://printer.invalid", client: local}
	video := newCloudVideo("global", "")
	video.update("fixture."+base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"device"}`))+".signature", nil)
	d := &rpcDispatcher{backend: backend, cfg: cfg, video: video, uploader: u, completed: make(map[string]rpcReply)}
	ctx := context.Background()
	history := []byte(`{"method":"get","params":{"getElapseInfor":1,"pageNo":1}}`)
	_, initial, _ := d.dispatch(ctx, requestPrefix+"1", false, history)
	if !strings.Contains(string(initial), `"upload":0`) || !strings.Contains(string(initial), id) {
		t.Fatalf("unexpected initial history: %s", initial)
	}
	request := fmt.Sprintf(`{"method":"set","params":{"ctrlVideoFiles":{"cmd":"upload","printId":%q,"file":"http://media.invalid/timelapse/sample.mp4","token":"test-token"}}}`, id)
	for i, requestID := range []string{"2", "4"} {
		_, response, _ := d.dispatch(ctx, requestPrefix+requestID, false, []byte(request))
		if string(response) != `{"code":0}` {
			t.Fatalf("upload was not admitted: %s", response)
		}
		select {
		case <-u.done:
		case <-time.After(5 * time.Second):
			t.Fatal("upload did not finish")
		}
		if i == 0 {
			_, unchanged, _ := d.dispatch(ctx, requestPrefix+"3", false, history)
			if u.record(id) != "" || !strings.Contains(string(unchanged), `"upload":0`) ||
				strings.Contains(string(unchanged), "cloud-record") {
				t.Fatalf("rejected storage write changed history: %s", unchanged)
			}
		}
	}
	if len(hosts) != 6 || u.record(id) != "cloud-record" {
		t.Fatalf("upload result: %v, %q", hosts, u.record(id))
	}
	rebound := newTimelapseUploads(cfg, "different-fixture-registration", local, nil)
	defer rebound.close()
	if record := rebound.record(id); record != "" {
		t.Fatal("different registration loaded the previous Cloud upload record")
	}
	restarted := newTimelapseUploads(cfg, "fixture-registration-token", local, nil)
	defer restarted.close()
	restarted.cloud.Transport = downloadTransport(func(*http.Request) (*http.Response, error) {
		t.Error("restored upload unexpectedly contacted Cloud")
		return nil, context.Canceled
	})
	d.uploader = restarted
	d.video = newCloudVideo("global", "")
	repeated := fmt.Sprintf(`{"method":"set","params":{"ctrlVideoFiles":{"cmd":"upload","printId":%q,"file":"http://media.invalid/timelapse/sample.mp4"}}}`, id)
	_, response, _ := d.dispatch(ctx, requestPrefix+"6", false, []byte(repeated))
	if string(response) != `{"code":0}` || restarted.done != nil {
		t.Fatalf("restored upload did not acknowledge without a new transfer: %s", response)
	}
	_, uploaded, _ := d.dispatch(ctx, requestPrefix+"5", false, history)
	for _, field := range []string{`"upload":1`, `"videoId":"cloud-record"`, `"cloudElapseVideoId":"cloud-record"`, `"cloudElapseVideold":"cloud-record"`} {
		if !strings.Contains(string(uploaded), field) {
			t.Fatalf("history after restart missing %s: %s", field, uploaded)
		}
	}
}

func TestCloudTimelapsePreview(t *testing.T) {
	const png = "\x89PNG\r\n\x1a\nfixture"
	const id = "0123456789abcdefghijklmn"
	const second = "123456789abcdefghijklmn0"
	released := make(chan struct{})
	reads := 0
	cfg := registration.Config{StateDir: t.TempDir(), Printer: registration.PrinterConfig{Model: "K2 Plus"}}
	reply := func(body string) *http.Response {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
	}
	local := &http.Client{Transport: downloadTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.Path != "/preview.png" {
			t.Error("unexpected local request")
		}
		reads++
		<-released
		return reply(png), nil
	})}
	u := newTimelapseUploads(cfg, "fixture-registration-token", local, nil)
	u.cfg.TemporaryDir = t.TempDir()
	u.storage = testTransferStorage(t, u.cfg.TemporaryDir)
	defer u.close()
	u.cloud.Transport = downloadTransport(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Host {
		case "api.crealitycloud.com":
			if req.Header.Get("User-Agent") != registration.CloudUserAgent || req.Header.Get("Accept") != "application/json" {
				t.Error("Creality request is missing the media API headers")
			}
			var body struct {
				LocalPrintID, FileName, ThumbnailMd5 string
				Printer                              struct{ InternalName, Name string }
			}
			if req.Method != http.MethodPost || req.URL.Path != "/api/cxy/v2/device/user/localPrint" ||
				json.NewDecoder(req.Body).Decode(&body) != nil || body.LocalPrintID != "f341cdd50c3ac2187f067e12" || body.FileName != "part.gcode" ||
				body.ThumbnailMd5 == "" || body.Printer.InternalName != "F008" || body.Printer.Name != "K2 Plus" {
				t.Error("invalid Cloud preview authorization request")
			}
			return reply(`{"code":0,"result":{"id":"fixture-job","uploadPolicy":{"Host":"https://fixture.oss-cn-shanghai.aliyuncs.com","Key":"sample/preview.png","OSSAccessKeyId":"fixture-key","Policy":"fixture-policy","Signature":"fixture-signature","Callback":"fixture-callback"}}}`), nil
		case "fixture.oss-cn-shanghai.aliyuncs.com":
			if req.Method != http.MethodPost || req.ParseMultipartForm(2<<20) != nil {
				t.Error("invalid preview multipart request")
				return reply(""), nil
			}
			defer req.MultipartForm.RemoveAll()
			file, header, err := req.FormFile("file")
			if err != nil {
				t.Error("preview file missing")
				return reply(""), nil
			}
			defer file.Close()
			data, err := io.ReadAll(file)
			if err != nil || string(data) != png || header.Header.Get("Content-Type") != "image/png" ||
				req.FormValue("key") != "sample/preview.png" || req.FormValue("callback") != "fixture-callback" {
				t.Error("unexpected preview upload")
			}
			return reply(""), nil
		default:
			t.Error("unexpected preview destination")
			return reply(""), nil
		}
	})
	u.queuePreview(context.Background(), id, "part.gcode", "fixture-token", u.localPreview("http://media.invalid/preview.png"))
	u.queuePreview(context.Background(), id, "part.gcode", "fixture-token", u.localPreview("http://media.invalid/preview.png"))
	oldSession, disconnect := context.WithCancel(context.Background())
	u.queuePreview(oldSession, second, "discard.gcode", "fixture-token", u.localPreview("http://media.invalid/discard.png"))
	disconnect()
	u.queuePreview(context.Background(), second, "part.gcode", "fixture-token", u.localPreview("http://media.invalid/preview.png"))

	u.mu.Lock()
	done := u.previewDone
	u.mu.Unlock()
	close(released)
	if done != nil {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("preview upload timed out")
		}
	}
	if reads != 2 {
		t.Fatalf("preview source reads: %d", reads)
	}
	rebound := newTimelapseUploads(cfg, "different-fixture-registration", local, nil)
	defer rebound.close()
	if rebound.previewMatches(id, "fixture-job") {
		t.Fatal("different registration loaded the previous hosted preview")
	}
	restarted := newTimelapseUploads(cfg, "fixture-registration-token", local, nil)
	for _, clip := range []string{id, second} {
		p := restarted.queuePreview(context.Background(), clip, "", "", nil)
		if p.URL != "https://fixture.oss-cn-shanghai.aliyuncs.com/sample/preview.png" || !restarted.previewMatches(clip, "fixture-job") {
			t.Fatalf("unexpected persisted preview: %+v", p)
		}
	}
}

func TestTimelapsePreviewSkipsUnusableResponseBody(t *testing.T) {
	for _, response := range []struct {
		name   string
		status int
		size   int64
	}{
		{"missing cover", http.StatusNotFound, -1},
		{"oversize cover", http.StatusOK, 2<<20 + 1},
	} {
		t.Run(response.name, func(t *testing.T) {
			body := &unusablePreviewBody{t: t}
			local := &http.Client{Transport: downloadTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: response.status, ContentLength: response.size, Body: body}, nil
			})}
			u := newTimelapseUploads(registration.Config{StateDir: t.TempDir()}, "fixture-registration-token", local, nil)
			u.cloud.Transport = downloadTransport(func(*http.Request) (*http.Response, error) {
				t.Fatal("unusable preview triggered a Cloud request")
				return nil, nil
			})
			p := u.uploadPreview(context.Background(), "fixture-job", "part.gcode", "fixture-token", u.localPreview("http://media.invalid/preview.png"))
			if p.URL != "" || !body.closed {
				t.Fatalf("expected no preview and a closed response body, got %+v, closed=%v", p, body.closed)
			}
		})
	}
}

type unusablePreviewBody struct {
	t      *testing.T
	closed bool
}

func (b *unusablePreviewBody) Read([]byte) (int, error) {
	b.t.Error("unusable preview response body was read")
	return 0, io.EOF
}

func (b *unusablePreviewBody) Close() error {
	b.closed = true
	return nil
}

func TestTimelapseHistoryUsesHostedCoverWithFilePreviews(t *testing.T) {
	const root = "timelapse"
	const coverURL = "https://fixture.oss-cn-shanghai.aliyuncs.com/sample/preview.png"
	cfg := registration.Config{
		StateDir: t.TempDir(),
		Cloud:    registration.CloudConfig{FilePreviews: true},
		Printer:  registration.PrinterConfig{MediaBaseURL: "http://media.invalid", TimelapseRoot: root},
	}
	duration := 3.0
	clip := timelapseFile{
		gcodeFile: gcodeFile{Path: "sample.mp4", Size: 128, Modified: 1},
		Gcode:     "sample.gcode",
		cover:     "sample.png",
		Duration:  &duration,
	}
	gcode := gcodeFile{Path: "sample.gcode", Size: 32, Modified: 1}
	id := mediaRecordID("gcodes", gcode)
	local := &http.Client{Transport: downloadTransport(func(req *http.Request) (*http.Response, error) {
		var body string
		switch req.URL.Path {
		case "/server/files/metadata":
			body = `{"result":{"filename":"sample.gcode","thumbnails":[{"relative_path":"sample.png","width":128,"height":128,"size":128}]}}`
		case "/server/files/list":
			body = `{"result":[{"path":"sample.gcode","size":32,"modified":1,"permissions":"r"}]}`
		default:
			t.Errorf("unexpected Moonraker request: %s", req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	uploader := newTimelapseUploads(cfg, "fixture-registration-token", local, nil)
	defer uploader.close()
	uploader.previews[id] = cloudPreview{ID: "fixture-print", URL: coverURL}
	d := &rpcDispatcher{cfg: cfg, backend: &moonraker{baseURL: "http://printer.invalid", client: local}, uploader: uploader, video: newCloudVideo("global", "")}
	ctx := context.Background()
	item := d.timelapseItem(ctx, ctx, root, clip)
	media := item["elapsefiles"].([]map[string]any)[0]
	if item["printId"] != "fixture-print" || media["upload"] != 0 {
		t.Fatalf("unexpected print identity or upload flag: %v, %v", item["printId"], media["upload"])
	}
	for _, field := range []string{"thumbnail", "cxy_thumbnail", "preview"} {
		if item[field] != coverURL || media[field] != coverURL {
			t.Errorf("%s did not use the hosted cover in both job and clip", field)
		}
	}
}

func TestTimelapseHostedCoverWithoutSourceGcode(t *testing.T) {
	const root = "timelapse"
	const coverURL = "https://fixture.oss-cn-shanghai.aliyuncs.com/sample/preview.png"
	duration := 3.0
	clip := timelapseFile{
		gcodeFile: gcodeFile{Path: "day/sample.mp4", Size: 128, Modified: 1},
		cover:     "day/sample.jpg",
		Duration:  &duration,
	}
	cfg := registration.Config{
		Printer: registration.PrinterConfig{MediaBaseURL: "http://media.invalid", TimelapseRoot: root},
	}
	id := mediaRecordID(root, clip.gcodeFile)
	d := &rpcDispatcher{cfg: cfg, video: newCloudVideo("global", ""), uploader: &timelapseUploads{
		previews: map[string]cloudPreview{id: {ID: "fixture-print", URL: coverURL}},
	}}
	ctx := context.Background()
	d.cfg.Cloud.TimelapseUpload = true
	local := d.timelapseItem(ctx, ctx, root, clip)
	if local["printId"] != id || local["preview"] != "http://media.invalid/timelapse/day/sample.jpg" {
		t.Fatalf("upload alone should retain the local cover: %v", local)
	}
	d.cfg.Cloud.FilePreviews = true
	item := d.timelapseItem(ctx, ctx, root, clip)
	media := item["elapsefiles"].([]map[string]any)[0]
	if item["printId"] != "fixture-print" || media["file"] != "http://media.invalid/timelapse/day/sample.mp4" {
		t.Fatalf("unexpected hosted print identity or clip URL: %v", item)
	}
	for _, field := range []string{"thumbnail", "cxy_thumbnail", "preview"} {
		if item[field] != coverURL || media[field] != coverURL {
			t.Errorf("%s did not use the hosted cover in both job and clip", field)
		}
	}
}

func TestCloudPreviewConvertsJPEG(t *testing.T) {
	want := image.Rect(0, 0, 16, 9)
	var source bytes.Buffer
	if err := jpeg.Encode(&source, image.NewRGBA(want), nil); err != nil {
		t.Fatal(err)
	}
	converted := cloudPreviewPNG(source.Bytes())
	img, err := png.Decode(bytes.NewReader(converted))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds() != want {
		t.Fatalf("converted dimensions = %v, want %v", img.Bounds(), want)
	}
}
