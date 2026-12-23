package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
	"github.com/gorilla/websocket"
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
	scripts             chan string
	backend             *moonraker
	entered, cancelled  chan struct{}
	started, cancelOnce sync.Once
	starts              atomic.Int32
}

func newActionFixture(t *testing.T) *actionFixture {
	t.Helper()
	f := &actionFixture{entered: make(chan struct{}), cancelled: make(chan struct{}), scripts: make(chan string, 8)}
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
	case "/printer/objects/query":
		if r.URL.Query().Has("configfile") {
			io.WriteString(w, `{"result":{"status":{"webhooks":{"state":"ready"},"configfile":{"settings":{"extruder":{"max_temp":350}}}}}}`)
		} else {
			http.Error(w, "offline", 503)
		}
	case "/printer/gcode/script":
		var body struct{ Script string }
		json.NewDecoder(r.Body).Decode(&body)
		f.scripts <- body.Script
		io.WriteString(w, `{"result":"ok"}`)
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

func TestLANStopCancelsQueuedCloudStarts(t *testing.T) {
	f := newActionFixture(t)
	broker := startCatalogSession(t, f.backend)
	body := `{"method":"set","params":{"opGcodeFile":"printbox:/local/part.gcode"}}`
	broker.request(t, 210, "1", body)
	<-f.entered
	broker.request(t, 211, "2", body)
	waitActionCount(t, f.backend, 2)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	socket := catalogLANSocket(t, &lanService{ctx: ctx, backend: f.backend})
	socket.WriteJSON(lanRequest{Method: "set", Params: map[string]json.RawMessage{"stop": json.RawMessage("1")}})
	select {
	case <-f.cancelled:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("cross-client Stop waited")
	}
	for range 2 {
		select {
		case <-broker.responses:
		case <-time.After(time.Second):
			t.Fatal("cancelled Cloud action reply missing")
		}
	}
	if f.starts.Load() != 1 {
		t.Fatalf("queued Cloud start survived LAN Stop: %d", f.starts.Load())
	}
}

func waitActionCount(t *testing.T, backend *moonraker, count int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		backend.actionGate.Lock()
		actual := len(backend.actions)
		backend.actionGate.Unlock()
		if actual >= count {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("actions were not admitted to the shared queue")
}

func TestOtherLANStopInvalidatesMulticolorAssignment(t *testing.T) {
	f := newActionFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := catalogLANSocket(t, &lanService{ctx: ctx, backend: f.backend})
	second := catalogLANSocket(t, &lanService{ctx: ctx, backend: f.backend})
	first.WriteMessage(websocket.TextMessage, []byte(testLANColorMatch))
	// A later action reply confirms the preceding assignment was processed.
	first.WriteJSON(lanRequest{Method: "set", Params: map[string]json.RawMessage{"unsupported": json.RawMessage("0")}})
	var reply map[string]any
	first.SetReadDeadline(time.Now().Add(time.Second))
	if err := first.ReadJSON(&reply); err != nil {
		t.Fatal(err)
	}
	waitActionsIdle(t, f.backend)
	second.WriteJSON(lanRequest{Method: "set", Params: map[string]json.RawMessage{"stop": json.RawMessage("1")}})
	select {
	case <-f.cancelled:
	case <-time.After(time.Second):
		t.Fatal("Stop missing")
	}
	first.WriteMessage(websocket.TextMessage, []byte(testLANMultiColorPrint))
	if err := first.ReadJSON(&reply); err != nil {
		t.Fatal(err)
	}
	failure, _ := reply["err"].(map[string]any)
	if failure["errcode"] != float64(400) || !strings.Contains(failure["value"].(string), "matching CFS assignments") {
		t.Fatalf("assignment survived another client's Stop: %v", reply)
	}
}

func TestMotionBudgetAcceptsExistingWireForms(t *testing.T) {
	for _, command := range []string{"g28", "G28\tX", "G1X10", "g28x", "G0 X10", "SDCARD_PRINT_FILE\tFILENAME=part.gcode"} {
		if !longPrinterScript(command) {
			t.Errorf("missing long action budget for %q", command)
		}
	}
	for _, command := range []string{"G10", "G100 X10", "M104 S200", "BOX_PRINT_INFO FILENAME=part.gcode"} {
		if longPrinterScript(command) {
			t.Errorf("extended quick-command budget for %q", command)
		}
	}
}

func TestCloudStopCancelsQueuedLANStarts(t *testing.T) {
	f := newActionFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	socket := catalogLANSocket(t, &lanService{ctx: ctx, backend: f.backend})
	start := lanRequest{Method: "set", Params: map[string]json.RawMessage{"opGcodeFile": json.RawMessage(`"printprt:/mnt/UDISK/printer_data/gcodes/part.gcode"`)}}
	socket.WriteJSON(start)
	<-f.entered
	socket.WriteJSON(start)
	waitActionCount(t, f.backend, 2)
	broker := startCatalogSession(t, f.backend)
	broker.request(t, 220, "3", `{"method":"set","params":{"stop":1}}`)
	select {
	case <-f.cancelled:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("cross-client Stop waited")
	}
	select {
	case p := <-broker.responses:
		if string(p.Payload) != `{"code":0}` {
			t.Fatalf("Stop: %s", p.Payload)
		}
	case <-time.After(time.Second):
		t.Fatal("Stop reply missing")
	}
	socket.SetReadDeadline(time.Now().Add(time.Second))
	for range 2 {
		var reply map[string]any
		if err := socket.ReadJSON(&reply); err != nil {
			t.Fatal(err)
		}
	}
	if f.starts.Load() != 1 {
		t.Fatalf("queued LAN start survived Cloud Stop: %d", f.starts.Load())
	}
}

func TestOnlyMotionAndStartReceiveLongActionBudget(t *testing.T) {
	backend, _ := newMoonraker("http://backend.invalid")
	var remaining time.Duration
	backend.client.Transport = downloadTransport(func(r *http.Request) (*http.Response, error) {
		deadline, _ := r.Context().Deadline()
		remaining = time.Until(deadline)
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"result":"ok"}`))}, nil
	})
	for _, command := range []string{"M104 S200", "BOX_PRINT_INFO FILENAME=part.gcode"} {
		if err := backend.script(t.Context(), command); err != nil {
			t.Fatal(err)
		}
		if remaining > 4*time.Second {
			t.Errorf("quick command %q received budget %s", command, remaining)
		}
	}
	for _, action := range []func() error{
		func() error { return backend.script(t.Context(), "G28\tX") },
		func() error { return backend.post(t.Context(), "/printer/print/start", `{"filename":"part.gcode"}`) },
	} {
		if err := action(); err != nil {
			t.Fatal(err)
		}
		if remaining > 4*time.Minute || remaining < 4*time.Minute-time.Second {
			t.Fatalf("long action must receive a four-minute maximum, got %s", remaining)
		}
	}
}

func TestLongActionPreservesShorterCallerDeadline(t *testing.T) {
	backend, _ := newMoonraker("http://backend.invalid")
	var remaining time.Duration
	backend.client.Transport = downloadTransport(func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		if !ok {
			t.Fatal("missing caller deadline")
		}
		remaining = time.Until(deadline)
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"result":"ok"}`))}, nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := backend.script(ctx, "G28"); err != nil {
		t.Fatal(err)
	}
	if remaining <= 0 || remaining > time.Second {
		t.Fatalf("shorter caller deadline was extended: %s", remaining)
	}
}

func TestQuickHeaterControlDoesNotWaitForLongAction(t *testing.T) {
	f := newActionFixture(t)
	broker := startCatalogSession(t, f.backend)
	broker.request(t, 230, "1", `{"method":"set","params":{"opGcodeFile":"printbox:/local/part.gcode"}}`)
	<-f.entered
	broker.request(t, 231, "2", `{"method":"set","params":{"nozzleTemp2":0}}`)
	select {
	case script := <-f.scripts:
		if script != "M104 S0" {
			t.Fatalf("heater command: %s", script)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("heater control waited behind print preparation")
	}
	broker.request(t, 232, "3", `{"method":"set","params":{"stop":1}}`)
	select {
	case <-f.cancelled:
	case <-time.After(time.Second):
		t.Fatal("Stop missing")
	}
}

func waitActionsIdle(t *testing.T, backend *moonraker) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		backend.actionGate.Lock()
		count := len(backend.actions)
		backend.actionGate.Unlock()
		if count == 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("accepted action did not finish")
}
