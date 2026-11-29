package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func TestTimelapseUploadPersistsCloudRecord(t *testing.T) {
	const clip = "fixture mp4"
	const id = "0123456789abcdefghijklmn"
	cfg := registration.Config{StateDir: t.TempDir()}
	reply := func(body string) *http.Response {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
	}
	local := &http.Client{Transport: downloadTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.Path != "/sample.mp4" {
			t.Errorf("unexpected media request: %s %s", req.Method, req.URL.Path)
		}
		return reply(clip), nil
	})}
	u := newTimelapseUploads(cfg, local, nil)
	defer u.close()
	var hosts []string
	u.cloud.Transport = downloadTransport(func(req *http.Request) (*http.Response, error) {
		hosts = append(hosts, req.URL.Host)
		switch req.URL.Host {
		case "api.crealitycloud.com":
			var body struct {
				Name string
				Size int
			}
			err := json.NewDecoder(req.Body).Decode(&body)
			if err != nil || req.Method != http.MethodPost || body.Name != "sample.mp4" || body.Size != len(clip) || len(req.Header["__CXY_JWTOKEN_"]) != 1 {
				t.Error("invalid preflight request")
			}
			return reply(`{"code":0,"result":{"enough":true,"vodCredential":{"accessKeyId":"vod-id","accessKeySecret":"vod-secret","securityToken":"vod-token","regionId":"cn-shanghai"},"createUploadVideoRequest":{"userData":{"Extend":{"ID":"cloud-record"}}}}}`), nil
		case "vod.cn-shanghai.aliyuncs.com":
			if err := req.ParseForm(); err != nil || req.Form.Get("Action") != "CreateUploadVideo" || req.Form.Get("Signature") == "" {
				t.Error("invalid upload address request")
			}
			address := base64.StdEncoding.EncodeToString([]byte(`{"Endpoint":"oss-cn-shanghai.aliyuncs.com","Bucket":"test-bucket","FileName":"folder/sample.mp4"}`))
			auth := base64.StdEncoding.EncodeToString([]byte(`{"AccessKeyId":"oss-id","AccessKeySecret":"oss-secret","SecurityToken":"oss-token"}`))
			body, _ := json.Marshal(map[string]string{"UploadAddress": address, "UploadAuth": auth, "VideoId": "storage-id"})
			return reply(string(body)), nil
		case "test-bucket.oss-cn-shanghai.aliyuncs.com":
			body, err := io.ReadAll(req.Body)
			if err != nil || req.Method != http.MethodPut || req.URL.Path != "/folder/sample.mp4" || string(body) != clip ||
				req.ContentLength != int64(len(clip)) || req.Header.Get("Content-MD5") == "" ||
				!strings.HasPrefix(req.Header.Get("Authorization"), "OSS oss-id:") {
				t.Error("invalid storage request")
			}
			return reply(""), nil
		default:
			t.Error("unexpected destination")
			return reply(""), nil
		}
	})
	if !u.submit(context.Background(), id, "http://media.invalid/sample.mp4", "sample.mp4", int64(len(clip)), "test-token", "device") {
		t.Fatal("upload was not accepted")
	}
	select {
	case <-u.done:
	case <-time.After(5 * time.Second):
		t.Fatal("upload did not finish")
	}
	if len(hosts) != 3 || u.record(id) != "cloud-record" {
		t.Fatalf("upload result: %v, %q", hosts, u.record(id))
	}
	restarted := newTimelapseUploads(cfg, local, nil)
	if record := restarted.record(id); record != "cloud-record" {
		t.Fatalf("persisted record = %q", record)
	}
}
