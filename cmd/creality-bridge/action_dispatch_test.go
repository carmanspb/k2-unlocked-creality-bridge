package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPrinterActionCanAcknowledgeAfterReadTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(3300 * time.Millisecond)
		io.WriteString(w, `{"result":"ok"}`)
	}))
	defer server.Close()
	backend, _ := newMoonraker(server.URL)
	if err := backend.script(t.Context(), "G28"); err != nil {
		t.Fatalf("long-running action falsely failed: %v", err)
	}
	if backend.client.Timeout != 3*time.Second {
		t.Fatal("action budget changed read timeout")
	}
}

type actionFixture struct {
	backend             *moonraker
	entered, cancelled  chan struct{}
	started, cancelOnce sync.Once
	starts              atomic.Int32
}

func newActionFixture(t *testing.T) *actionFixture {
	t.Helper()
	f := &actionFixture{entered: make(chan struct{}), cancelled: make(chan struct{})}
	server := httptest.NewServer(http.HandlerFunc(f.serveHTTP))
	t.Cleanup(server.Close)
	f.backend, _ = newMoonraker(server.URL)
	return f
}

func (f *actionFixture) serveHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/server/files/list":
		io.WriteString(w, `{"result":[{"path":"part.gcode","permissions":"r"}]}`)
	case "/printer/print/start":
		io.Copy(io.Discard, r.Body)
		f.starts.Add(1)
		f.started.Do(func() { close(f.entered) })
		<-r.Context().Done()
	case "/printer/print/cancel":
		f.cancelOnce.Do(func() { close(f.cancelled) })
		io.WriteString(w, `{"result":"ok"}`)
	default:
		http.Error(w, "offline", 503)
	}
}

func TestCloudStopInterruptsActionAndRejectsQueuedStarts(t *testing.T) {
	f := newActionFixture(t)
	broker := startCatalogSession(t, f.backend)
	body := `{"method":"set","params":{"opGcodeFile":"printbox:/local/part.gcode"}}`
	broker.request(t, 200, "1", body)
	<-f.entered
	broker.request(t, 201, "1", body)
	broker.request(t, 202, "2", body)
	broker.request(t, 203, "3", `{"method":"set","params":{"stop":1}}`)
	select {
	case <-f.cancelled:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Stop waited for a long-running action")
	}
	replies := make(map[string]int)
	for replies["1"] < 2 || replies["2"] < 1 || replies["3"] < 1 {
		select {
		case p := <-broker.responses:
			id := strings.TrimPrefix(p.TopicName, responsePrefix)
			if id == "1" && !strings.Contains(string(p.Payload), "Command result unknown") {
				t.Fatalf("uncertain result lost: %s", p.Payload)
			}
			if id == "2" && string(p.Payload) != `{"code":-1}` {
				t.Fatalf("queued start not rejected: %s", p.Payload)
			}
			if id == "3" && string(p.Payload) != `{"code":0}` {
				t.Fatalf("Stop failed: %s", p.Payload)
			}
			replies[id]++
		case <-time.After(5 * time.Second):
			t.Fatal("missing action reply")
		}
	}
	if f.starts.Load() != 1 {
		t.Fatalf("%d starts reached backend after Stop", f.starts.Load())
	}
}

func TestLANStopInterruptsActionOnSameSocket(t *testing.T) {
	f := newActionFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	socket := catalogLANSocket(t, &lanService{ctx: ctx, backend: f.backend})
	start := lanRequest{Method: "set", Params: map[string]json.RawMessage{"opGcodeFile": json.RawMessage(`"printprt:/mnt/UDISK/printer_data/gcodes/part.gcode"`)}}
	if err := socket.WriteJSON(start); err != nil {
		t.Fatal(err)
	}
	<-f.entered
	if err := socket.WriteJSON(start); err != nil {
		t.Fatal(err)
	}
	if err := socket.WriteJSON(lanRequest{Method: "set", Params: map[string]json.RawMessage{"stop": json.RawMessage("1")}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-f.cancelled:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Stop waited for long action on same socket")
	}
	socket.SetReadDeadline(time.Now().Add(time.Second))
	var reply map[string]any
	if err := socket.ReadJSON(&reply); err != nil {
		t.Fatal(err)
	}
	if f.starts.Load() != 1 {
		t.Fatalf("%d starts reached backend after Stop", f.starts.Load())
	}
}

func TestUnknownActionResultIsCachedWithoutRetry(t *testing.T) {
	backend, _ := newMoonraker("http://backend.invalid")
	var calls atomic.Int32
	backend.client.Transport = downloadTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, errors.New("synthetic lost acknowledgment")
	})
	d := &rpcDispatcher{backend: backend, cfg: registration.Config{Printer: registration.PrinterConfig{BackendProfile: "k2-unlocked"}}, backendCompatible: true}
	body := []byte(`{"method":"set","params":{"gcodeCmd":"G28"}}`)
	for range 2 {
		_, reply, _ := d.dispatch(t.Context(), requestPrefix+"1", false, body)
		if !strings.Contains(string(reply), "Command result unknown") {
			t.Fatalf("uncertain response: %s", reply)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("uncertain action was retried %d times", calls.Load())
	}
}
