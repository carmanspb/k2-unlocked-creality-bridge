package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func TestCloudFilamentPublishesResultsForAcceptedRequests(t *testing.T) {
	submissions := 0
	backend := &moonraker{baseURL: "http://moonraker.example.test", client: &http.Client{
		Transport: downloadTransport(func(req *http.Request) (*http.Response, error) {
			var payload struct{ Request map[string]any }
			if req.Method != http.MethodPost || json.NewDecoder(req.Body).Decode(&payload) != nil {
				t.Fatal("invalid CFS request")
			}
			var result string
			switch req.URL.Path {
			case "/printer/box/api/info":
				result = fmt.Sprintf(`"backend_ready":true,"topology":"fixture","next_request_id":"fixture:%d"`, submissions+1)
			case "/printer/box/api/submit":
				submissions++
				id := fmt.Sprintf("fixture:%d", submissions)
				if payload.Request["request_id"] != id {
					t.Fatalf("unexpected submit reference: %v", payload.Request)
				}
				result = fmt.Sprintf(`"operation":{"request_id":%q,"state":"accepted"}`, id)
			case "/printer/box/api/result":
				switch payload.Request["request_id"] {
				case "fixture:1":
					result = `"operation":{"request_id":"fixture:1","state":"succeeded"}`
				case "fixture:2":
					result = `"operation":{"request_id":"fixture:2","state":"failed","error":{"message":"[BOX]: Loaded slot changed before unload"}}`
				default:
					t.Fatalf("unexpected result reference: %v", payload.Request)
				}
			default:
				t.Fatalf("unexpected CFS request: %s", req.URL.Path)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(
				`{"result":{"ok":true,"api_version":1,` + result + `}}`))}, nil
		}),
	}}
	d := &rpcDispatcher{
		backend: backend, statusRefresh: make(chan struct{}, 1),
		cfg: registration.Config{Printer: registration.PrinterConfig{
			Controls: registration.ControlConfig{NativeCFS: true},
		}},
	}
	for _, step := range []struct {
		id, request    string
		busy, terminal int
		failed         bool
	}{
		{"1", `{"method":"set","params":{"feed":1,"cId":"T1B"}}`, 1, 3, false},
		{"2", `{"method":"set","params":{"feed":0,"cId":"T1B"}}`, 11, 0, true},
	} {
		topic := requestPrefix + step.id
		_, reply, _ := d.dispatch(t.Context(), topic, false, []byte(step.request))
		if string(reply) != `{"code":0}` {
			t.Fatalf("operation was not accepted: %s", reply)
		}
		select {
		case <-d.statusRefresh:
		default:
			t.Fatal("accepted operation did not wake Cloud status reporting")
		}
		busy := map[string]any{"feedState": 0}
		backend.reportCFSReadback(t.Context(), busy)
		reportCloudCFSError(busy, nil)
		terminal := map[string]any{"feedState": 0}
		backend.reportCFSReadback(t.Context(), terminal)
		reportCloudCFSError(terminal, busy)
		if busy["feedState"] != step.busy || terminal["feedState"] != step.terminal ||
			(terminal["err"] != nil) != step.failed {
			t.Fatalf("unexpected Cloud transition: %v -> %v", busy, terminal)
		}
		_, replay, _ := d.dispatch(t.Context(), topic, false, []byte(step.request))
		if string(replay) != string(reply) || backend.cfsReadback.active() {
			t.Fatal("MQTT replay changed an operation that already completed")
		}
	}
	if submissions != 2 {
		t.Fatalf("submitted %d requests, expected two", submissions)
	}
}

func TestLANNativeMaterialEditReadsBackSupportedTemperature(t *testing.T) {
	writes := 0
	backend := &moonraker{baseURL: "http://moonraker.example.test", client: &http.Client{
		Transport: downloadTransport(func(req *http.Request) (*http.Response, error) {
			var payload struct {
				Request struct{ Changes map[string]any }
			}
			if req.URL.Path != "/printer/box/api/profile" || json.NewDecoder(req.Body).Decode(&payload) != nil {
				t.Fatal("unexpected CFS profile request")
			}
			if changes := payload.Request.Changes; changes != nil {
				if changes["target_temp"] != float64(225) || changes["pressure_advance"] != nil {
					t.Fatalf("unexpected native profile changes: %v", changes)
				}
				writes++
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(
				`{"result":{"ok":true,"api_version":1,"topology":"fixture","revision":"1","profile":{"target_temperature":220}}}`))}, nil
		}),
	}}
	d := &rpcDispatcher{backend: backend, cfg: registration.Config{Printer: registration.PrinterConfig{
		Controls: registration.ControlConfig{NativeCFS: true},
	}}}
	raw := json.RawMessage(`{"boxId":1,"id":1,"vendor":"Fixture","name":"Test PLA","type":"PLA","color":"#01234AB","minTemp":220.00000001,"maxTemp":225.00000001}`)
	if !lanModifyMaterial(t.Context(), d, raw) || writes != 1 {
		t.Fatal("native temperature edit without an unsupported pressure value was not saved")
	}
	target := 225
	port := (nativeCFS{}).port("T1B", nativeCFSSlot{TargetTemperature: &target})
	details := map[string]any{}
	addLANMaterialDetails(details, port)
	if details["minTemp"] != "220" || details["maxTemp"] != "225" {
		t.Fatalf("desktop did not receive the updated temperatures: %v", details)
	}
}
