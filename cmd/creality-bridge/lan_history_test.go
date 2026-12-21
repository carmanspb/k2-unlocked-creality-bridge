package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func TestLANHistoryIsAvailableInReadOnlyMode(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/server/history/list" ||
			r.URL.Query().Get("limit") != "100" || r.URL.Query().Get("order") != "desc" {
			t.Errorf("unexpected history request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"result":{"jobs":[
			{"job_id":"000012","filename":"fixture.gcode","status":"completed","start_time":100,"end_time":125,"metadata":{"size":123}},
			{"job_id":"000011","filename":"cancelled.gcode","status":"cancelled","start_time":50,"end_time":60},
			{"job_id":"000010","filename":"active.gcode","status":"in_progress","start_time":150},
			{"job_id":"000009","filename":"../outside.gcode","status":"completed","start_time":25}
		]}}`)
	}))
	defer upstream.Close()
	backend, err := newMoonraker(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	service := &lanService{backend: backend, cfg: registration.Config{LAN: registration.LANConfig{ReadOnly: true}}}
	reply := service.request(context.Background(), lanRequest{Method: "get",
		Params: map[string]json.RawMessage{"reqHistory": json.RawMessage("1")}}, &lanPrintMatch{})
	history, ok := reply["historyList"].([]lanHistoryRecord)
	if !ok || len(history) != 2 || history[0] != (lanHistoryRecord{
		ID: "000012", Filename: gcodeRoot + "fixture.gcode", Start: 100, Duration: 25, Finished: 1, Size: 123,
	}) || history[1].Finished != 0 {
		t.Fatalf("unexpected LAN history: %#v", reply)
	}
}
