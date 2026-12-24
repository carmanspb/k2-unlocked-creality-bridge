package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func TestCFSOperationsUseSharedAPI(t *testing.T) {
	calls := make(chan string, 20)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Request map[string]any }
		if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil || body.Request["api_version"] != float64(1) {
			t.Error("invalid shared API request")
		}
		switch r.URL.Path {
		case "/printer/box/api/info":
			calls <- "info"
			fmt.Fprint(w, `{"result":{"ok":true,"api_version":1,"backend_ready":true,"next_request_id":"fixture:1","topology":"fixture-topology"}}`)
		case "/printer/box/api/submit":
			op, _ := body.Request["operation"].(string)
			calls <- op
			if body.Request["request_id"] != "fixture:1" || body.Request["topology"] != "fixture-topology" {
				t.Error("missing request ID or topology")
			}
			if op == "load" && (body.Request["slot"] != "external" || body.Request["temperature"] != float64(210)) {
				t.Error("incorrect external feed request")
			}
			if op == "unload" && (body.Request["slot"] != "external" || body.Request["temperature"] != nil) {
				t.Error("incorrect default feed request")
			}
			if op == "rfid_refresh" && (body.Request["slot"] != float64(1) || body.Request["temperature"] != nil) {
				t.Error("incorrect RFID request")
			}
			fmt.Fprint(w, `{"result":{"ok":true,"api_version":1,"operation":{"request_id":"fixture:1","state":"accepted"}}}`)
		case "/printer/box/api/profile":
			if body.Request["changes"] == nil {
				calls <- "read"
			} else {
				calls <- "edit"
				want := map[string]any{"brand": "Example", "name": "Blue PLA", "material": "PLA", "color": "3366FF"}
				changes, _ := body.Request["changes"].(map[string]any)
				switch changes["name"] {
				case "Renamed PLA":
					want["name"] = "Renamed PLA"
				case "Hotter PLA":
					want["name"] = "Hotter PLA"
					want["target_temp"] = float64(225)
				}
				if body.Request["if_revision"] != "fixture-revision" || body.Request["topology"] != "fixture-topology" ||
					!reflect.DeepEqual(changes, want) {
					t.Errorf("unexpected profile edit: %v", changes)
				}
			}
			fmt.Fprint(w, `{"result":{"ok":true,"api_version":1,"revision":"fixture-revision","topology":"fixture-topology","profile":{"brand":"Example","name":"Blue PLA","material":"PLA","color":"3366FF","target_temperature":220}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &rpcDispatcher{backend: backend, completed: make(map[string]rpcReply), cfg: registration.Config{
		Printer: registration.PrinterConfig{Controls: registration.ControlConfig{NativeCFS: true}},
	}}
	for i, step := range []struct {
		body string
		code int
	}{
		{`{"method":"set","params":{"cId":"T1B","cRFIDRefresh":1}}`, 0},
		{`{"method":"set","params":{"feed":1,"feedStateTemp2":210,"cId":"R1A"}}`, 0},
		{`{"method":"get","params":{"cId":"T1B"}}`, 0},
		{`{"method":"set","params":{"cId":"T1B","cBrandName":"Example","name":"Blue PLA","filamentType":"PLA","filamentsColor":"#FF3366FF","nozzleTempMin":"","nozzleTempMax":"","cPressureAdvance":""}}`, 0},
		{`{"method":"set","params":{"cId":"T1B","cBrandName":"Example","name":"Blue PLA","filamentType":"PLA","filamentsColor":"#FF3366FF","nozzleTempMin":"190","nozzleTempMax":"","cPressureAdvance":""}}`, -1},
		{`{"method":"set","params":{"cId":"R1A","cRFIDRefresh":1}}`, -1},
		{`{"method":"set","params":{"feed":0}}`, 0},
		{`{"method":"set","params":{"feed":0,"feedStateTemp2":null}}`, -1},
		{`{"method":"set","params":{"feed":0,"unknown":1}}`, -1},
	} {
		topic, reply, _ := d.dispatch(context.Background(), fmt.Sprintf("%s%d", requestPrefix, i+1), false, []byte(step.body))
		var value struct {
			Code                         *int
			FilamentsColor               string
			NozzleTempMin, NozzleTempMax string
		}
		if topic == "" || json.Unmarshal(reply, &value) != nil || value.Code == nil || *value.Code != step.code {
			t.Fatalf("unexpected reply: %s", reply)
		}
		if i == 2 && (value.FilamentsColor != "#FF3366FF" || value.NozzleTempMin != "215" || value.NozzleTempMax != "220") {
			t.Errorf("unexpected profile readback: %s", reply)
		}
	}
	_, detail, _ := d.dispatch(t.Context(), requestPrefix+"21", false, []byte(`{"method":"get","params":{"cId":"T1B"}}`))
	var slot struct{ Result map[string]any }
	if err := json.Unmarshal(detail, &slot); err != nil || slot.Result == nil {
		t.Fatalf("unexpected slot detail: %s", detail)
	}
	for i, edit := range []struct{ name, maximum string }{
		{"Renamed PLA", "220"},
		{"Hotter PLA", "225"},
	} {
		slot.Result["name"] = edit.name
		slot.Result["nozzleTempMax"] = edit.maximum
		params, err := json.Marshal(slot.Result)
		if err != nil {
			t.Fatal(err)
		}
		request := fmt.Appendf(nil, `{"method":"set","params":%s}`, params)
		_, reply, _ := d.dispatch(t.Context(), fmt.Sprintf("%s%d", requestPrefix, 22+i), false, request)
		if string(reply) != `{"code":0}` {
			t.Fatalf("unexpected result for %s: %s", edit.name, reply)
		}
	}

	close(calls)
	var got []string
	for call := range calls {
		got = append(got, call)
	}
	if want := []string{"info", "rfid_refresh", "info", "load", "read", "read", "edit", "read", "info", "unload", "read", "read", "edit", "read", "edit"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("calls: %v, want %v", got, want)
	}
}
