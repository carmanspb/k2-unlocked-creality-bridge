package main

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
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
