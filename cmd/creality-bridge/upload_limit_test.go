package main

import (
	"bytes"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func TestLANRejectsConcurrentUploadBeforeReadingBody(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	service := uploadLimitService(t, entered, release)
	first := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); service.upload(first, uploadLimitRequest()) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("first upload did not reach backend")
	}
	second := httptest.NewRecorder()
	reader := &countUploadReads{}
	request := uploadLimitRequest()
	request.Body = io.NopCloser(reader)
	// A replacement LAN listener sharing Moonraker must share admission too.
	replacement := &lanService{backend: service.backend, cfg: service.cfg}
	replacement.upload(second, request)
	close(release)
	<-done
	if second.Code != 503 || reader.reads != 0 {
		t.Fatalf("busy upload status=%d body reads=%d", second.Code, reader.reads)
	}
	if first.Code != 200 {
		t.Fatalf("first upload status=%d", first.Code)
	}
	// After completion the slot must be reusable; malformed requests release it.
	invalid := httptest.NewRecorder()
	bad := uploadLimitRequest()
	bad.Header.Set("Content-Type", "not-multipart")
	service.upload(invalid, bad)
	if invalid.Code != 400 {
		t.Fatalf("slot leaked after completion: %d", invalid.Code)
	}
	invalid = httptest.NewRecorder()
	service.upload(invalid, bad)
	if invalid.Code != 400 {
		t.Fatalf("slot leaked on failure: %d", invalid.Code)
	}
}

func TestLANUploadLoadedFileConflict(t *testing.T) {
	const conflict = "File is currently in use. Finish or cancel the print, or upload under a different filename.\n"
	const gateway = "Moonraker did not accept the upload\n"
	const validAck = `{"item":{"root":"gcodes","path":"fixture.gcode"}}`
	for _, tc := range []struct {
		name, body   string
		upstream     int
		wantStatus   int
		wantBody     string
		transportErr bool
	}{
		{"loaded-message", `{"error":{"code":403,"message":"File is loaded, upload not permitted"}}`, 403, 409, conflict, false},
		{"loaded-traceback", `{"error":{"code":403,"message":"Forbidden","traceback":"Traceback (most recent call last):\n  File \"/private/fixture.py\", line 1\ntornado.web.HTTPError: HTTP 403: Forbidden (File is loaded, upload not permitted)\n"}}`, 403, 409, conflict, false},
		{"unauthorized", `{"error":{"code":401,"message":"Invalid API Key"}}`, 401, 502, gateway, false},
		{"forbidden", `{"error":{"code":403,"message":"Forbidden","traceback":"tornado.web.HTTPError: HTTP 403: Forbidden (Invalid API Key)\n"}}`, 403, 502, gateway, false},
		{"permission", `{"error":{"code":403,"message":"Permission denied","traceback":"PermissionError: /private/path"}}`, 403, 502, gateway, false},
		{"unrelated-traceback", `{"error":{"code":403,"message":"Forbidden","traceback":"OtherError: HTTP 403: Forbidden (File is loaded, upload not permitted)"}}`, 403, 502, gateway, false},
		{"nonfinal-traceback", `{"error":{"code":403,"message":"Forbidden","traceback":"tornado.web.HTTPError: HTTP 403: Forbidden (File is loaded, upload not permitted)\nOtherError: permission denied"}}`, 403, 502, gateway, false},
		{"near-message", `{"error":{"code":403,"message":"File is loaded, upload not permitted to this user"}}`, 403, 502, gateway, false},
		{"no-code", `{"error":{"message":"File is loaded, upload not permitted"}}`, 403, 502, gateway, false},
		{"wrong-code", `{"error":{"code":401,"message":"File is loaded, upload not permitted"}}`, 403, 502, gateway, false},
		{"wrong-status", `{"error":{"code":403,"message":"File is loaded, upload not permitted"}}`, 500, 502, gateway, false},
		{"malformed", `{"error":{"code":403,"message":"File is loaded, upload not permitted"}`, 403, 502, gateway, false},
		{"oversized", `{"error":{"code":403,"message":"File is loaded, upload not permitted","traceback":"` + strings.Repeat("x", 64*1024) + `"}}`, 403, 502, gateway, false},
		{"server-error", `{"error":{"code":500,"message":"private storage failure"}}`, 500, 502, gateway, false},
		{"wrong-ack", `{"item":{"root":"gcodes","path":"wrong.gcode"}}`, 201, 502, gateway, false},
		{"transport", "", 0, 502, gateway, true},
		{"success", validAck, 201, 200, "", false},
	} {
		for _, agent := range []string{"OrcaSlicer/2.5.4", "OrcaSlicer/2.5.5", "CrealityPrint/7.3.3.6465", "CrealityPrint/7.3.4.6465"} {
			t.Run(tc.name+"/"+agent, func(t *testing.T) {
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodPost || r.URL.Path != "/server/files/upload" {
						t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL.Path)
						http.NotFound(w, r)
						return
					}
					reader, err := r.MultipartReader()
					if err != nil {
						t.Error(err)
						http.Error(w, "malformed upload", 400)
						return
					}
					root, err := reader.NextPart()
					if err != nil {
						t.Error(err)
						return
					}
					rootBody, _ := io.ReadAll(root)
					file, err := reader.NextPart()
					if err != nil {
						t.Error(err)
						return
					}
					payload, _ := io.ReadAll(file)
					if root.FormName() != "root" || string(rootBody) != "gcodes" ||
						file.FormName() != "file" || file.FileName() != "fixture.gcode" || string(payload) != "G1 X1\n" {
						t.Error("upstream upload did not preserve multipart fields and G-code")
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.upstream)
					_, _ = io.WriteString(w, tc.body)
				}))
				defer upstream.Close()
				backend, err := newMoonraker(upstream.URL)
				if err != nil {
					t.Fatal(err)
				}
				configureTestStorage(t, backend)
				if tc.transportErr {
					backend.client.Transport = downloadTransport(func(*http.Request) (*http.Response, error) {
						return nil, errors.New("private backend transport failure")
					})
				}
				service := &lanService{backend: backend, cfg: registration.Config{
					LAN: registration.LANConfig{UploadDir: backend.temporaryDirectory},
				}}
				request := uploadLimitRequest()
				request.Header.Set("User-Agent", agent)
				response := httptest.NewRecorder()
				service.httpHandler().ServeHTTP(response, request)
				wantBody := tc.wantBody
				if tc.wantStatus == http.StatusOK {
					wantBody = "OK"
					if strings.HasPrefix(agent, "CrealityPrint/") {
						wantBody = `{"code":0,"message":"OK"}`
						if response.Header().Get("Content-Type") != "application/json" {
							t.Fatal("Creality Print success acknowledgment lost JSON content type")
						}
					}
				}
				if response.Code != tc.wantStatus || response.Body.String() != wantBody {
					t.Fatalf("upload returned %d %q, want %d %q", response.Code, response.Body.String(), tc.wantStatus, wantBody)
				}
				entries, err := os.ReadDir(backend.temporaryDirectory)
				if err != nil || len(entries) != 1 || entries[0].Name() != ".bridge-transfer.lock" || backend.storage.reserved != 0 || backend.lanUploadActive.Load() {
					t.Fatalf("upload did not release staging/admission: %v %v", entries, err)
				}
			})
		}
	}
}

type countUploadReads struct{ reads int }

func (r *countUploadReads) Read([]byte) (int, error) { r.reads++; return 0, io.EOF }

func uploadLimitService(t *testing.T, entered, release chan struct{}) *lanService {
	t.Helper()
	backend, _ := newMoonraker("http://backend.invalid")
	configureTestStorage(t, backend)
	backend.client.Transport = downloadTransport(func(r *http.Request) (*http.Response, error) {
		select {
		case entered <- struct{}{}:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		return &http.Response{StatusCode: 201, Body: io.NopCloser(strings.NewReader(`{"item":{"root":"gcodes","path":"fixture.gcode"}}`))}, nil
	})
	return &lanService{backend: backend, cfg: registration.Config{LAN: registration.LANConfig{UploadDir: backend.temporaryDirectory}}}
}

func uploadLimitRequest() *http.Request {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, _ := form.CreateFormFile("file", "fixture.gcode")
	_, _ = io.WriteString(part, "G1 X1\n")
	_ = form.Close()
	r := httptest.NewRequest("POST", "/upload/fixture.gcode", &body)
	r.SetPathValue("name", "fixture.gcode")
	r.Header.Set("Content-Type", form.FormDataContentType())
	return r
}
