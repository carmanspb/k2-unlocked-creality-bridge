package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// Both clients share the pending Cloud transfer as well as Moonraker state.
func TestStopFromEitherClientCancelsPendingCloudPrint(t *testing.T) {
	for _, origin := range []string{"LAN", "Cloud"} {
		for _, phase := range []string{"download", "upload", "handoff", "start"} {
			for _, reject := range []bool{false, true} {
				name := origin + "/" + phase + "/" + map[bool]string{false: "accepted", true: "rejected"}[reject]
				t.Run(name, func(t *testing.T) { testPendingCloudStop(t, origin, phase, reject) })
			}
		}
	}
}

type cancelledTransferFixture struct {
	t                *testing.T
	phase            string
	reject           bool
	reached, release chan struct{}
	mu               sync.Mutex
	events           []string
}

func (f *cancelledTransferFixture) record(event string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, event)
}

func (f *cancelledTransferFixture) block(ctx context.Context) error {
	close(f.reached)
	select {
	case <-f.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func cancelFixtureResponse(body string) *http.Response {
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func (f *cancelledTransferFixture) backendRequest(r *http.Request) (*http.Response, error) {
	switch r.URL.Path {
	case "/server/files/list":
		return cancelFixtureResponse(`{"result":[]}`), nil
	case "/server/files/upload":
		if f.phase == "upload" {
			if err := f.block(r.Context()); err != nil {
				return nil, err
			}
		}
		f.record("upload")
		// Model an upload acknowledgment arriving at the cancellation boundary.
		if f.phase == "handoff" {
			_ = f.block(r.Context())
		}
		return cancelFixtureResponse(`{"item":{"root":"gcodes","path":"fixture.gcode"}}`), nil
	case "/printer/print/start":
		f.record("start")
		if f.phase == "start" {
			if err := f.block(r.Context()); err != nil {
				return nil, err
			}
		}
	case "/printer/print/cancel":
		f.record("cancel")
		if f.reject {
			return nil, errors.New("synthetic cancel rejection")
		}
	default:
		f.t.Errorf("unexpected request %s", r.URL.Path)
	}
	return cancelFixtureResponse(`{"result":"ok"}`), nil
}

func (f *cancelledTransferFixture) download(r *http.Request) (*http.Response, error) {
	if f.phase == "download" {
		if err := f.block(r.Context()); err != nil {
			return nil, err
		}
	}
	reply := cancelFixtureResponse("G1 X1\n")
	reply.ContentLength = 6
	return reply, nil
}

func testPendingCloudStop(t *testing.T, origin, phase string, reject bool) {
	f := &cancelledTransferFixture{t: t, phase: phase, reject: reject, reached: make(chan struct{}), release: make(chan struct{})}
	backend, _ := newMoonraker("http://backend.invalid")
	configureTestStorage(t, backend)
	backend.client.Transport = downloadTransport(f.backendRequest)
	transfers := newCloudTransfers([]string{"fixture.invalid"}, backend, nil)
	defer transfers.close()
	transfers.client.Transport = downloadTransport(f.download)
	if !transfers.admit(t.Context(), "https://fixture.invalid/fixture.gcode", true, true, nil) {
		t.Fatal("download rejected")
	}
	awaitTransferEvent(t, f.reached)
	stopFixtureClient(t, backend, transfers, origin, reject)
	close(f.release)
	awaitTransferEvent(t, transfers.job.done)
	want := []string{"cancel"}
	switch phase {
	case "handoff":
		want = []string{"upload", "cancel"}
	case "start":
		want = []string{"upload", "start", "cancel"}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !reflect.DeepEqual(f.events, want) {
		t.Fatalf("backend sequence %v, want %v", f.events, want)
	}
}

func stopFixtureClient(t *testing.T, backend *moonraker, transfers *cloudTransfers, origin string, reject bool) {
	t.Helper()
	if origin == "LAN" {
		service := &lanService{backend: backend}
		reply := service.request(t.Context(), lanRequest{Method: "set", Params: map[string]json.RawMessage{"stop": json.RawMessage("1")}}, &lanPrintMatch{})
		if (reply != nil) != reject {
			t.Fatalf("unexpected LAN cancel reply: %v", reply)
		}
		return
	}
	d := &rpcDispatcher{backend: backend, transfers: transfers}
	_, reply, _ := d.dispatch(t.Context(), requestPrefix+"1", false, []byte(`{"method":"set","params":{"stop":1}}`))
	if (string(reply) == `{"code":0}`) == reject {
		t.Fatalf("unexpected Cloud cancel reply: %s", reply)
	}
}

func awaitTransferEvent(t *testing.T, event <-chan struct{}) {
	t.Helper()
	select {
	case <-event:
	case <-time.After(time.Second):
		t.Fatal("transfer event did not arrive")
	}
}

func TestCloudTransferAdmissionWaitsForStop(t *testing.T) {
	backend, _ := newMoonraker("http://backend.invalid")
	configureTestStorage(t, backend)
	cancelEntered, releaseCancel := make(chan struct{}), make(chan struct{})
	backend.client.Transport = downloadTransport(func(*http.Request) (*http.Response, error) {
		close(cancelEntered)
		<-releaseCancel
		return cancelFixtureResponse(`{"result":"ok"}`), nil
	})
	transfers := newCloudTransfers([]string{"fixture.invalid"}, backend, nil)
	defer transfers.close()
	transfers.client.Transport = downloadTransport(func(*http.Request) (*http.Response, error) { return nil, errors.New("synthetic download failure") })
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		if err := backend.printAction(t.Context(), "cancel"); err != nil {
			t.Error(err)
		}
	}()
	awaitTransferEvent(t, cancelEntered)
	admitted := make(chan bool, 1)
	go func() { admitted <- transfers.admit(t.Context(), "https://fixture.invalid/new.gcode", true, true, nil) }()
	select {
	case <-admitted:
		close(releaseCancel)
		awaitTransferEvent(t, stopped)
		t.Fatal("new transfer admitted before cancellation finished")
	case <-time.After(30 * time.Millisecond):
	}
	close(releaseCancel)
	awaitTransferEvent(t, stopped)
	if !<-admitted {
		t.Fatal("new transfer after Stop was rejected")
	}
}

func TestCloudTransferLifecycleRetainsCurrentCancellationOwner(t *testing.T) {
	backend, _ := newMoonraker("http://backend.invalid")
	configureTestStorage(t, backend)
	first := newCloudTransfers(nil, backend, nil)
	first.resetSession()
	if backend.transfers.Load() != first {
		t.Fatal("session reset detached cancellation owner")
	}
	second := newCloudTransfers(nil, backend, nil)
	first.close()
	if backend.transfers.Load() != second {
		t.Fatal("closing old transfers detached current owner")
	}
	second.close()
	if backend.transfers.Load() != nil {
		t.Fatal("closed transfers retained cancellation owner")
	}
}
