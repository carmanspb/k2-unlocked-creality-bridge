package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func TestSettingsRPC(t *testing.T) {
	scripts := make(chan string, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/printer/objects/query":
			fmt.Fprint(w, `{"result":{"status":{"webhooks":{"state":"ready"},"configfile":{"settings":{"extruder":{"max_temp":300},"heater_bed":{"max_temp":120},"heater_generic chamber_heater":{"max_temp":65}}}}}}`)
		case "/printer/gcode/script":
			var body struct{ Script string }
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("invalid script request")
			}
			scripts <- body.Script
			fmt.Fprint(w, `{"result":"ok"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &rpcDispatcher{backend: backend, completed: make(map[string]rpcReply),
		cfg: registration.Config{
			ChamberHeater: "heater_generic chamber_heater",
			Printer: registration.PrinterConfig{Controls: registration.ControlConfig{
				PeripheralProfile: "stock-k2", MaxSpeedPercent: 300, MaxFlowPercent: 200,
			}},
		}}
	for i, test := range []struct{ param, script string }{
		{`"nozzleTemp2":210`, "M104 S210"},
		{`"bedTemp2":0`, "M140 S0"},
		{`"boxTemp2":65`, "SET_HEATER_TEMPERATURE HEATER=chamber_heater TARGET=65"},
		{`"setFeedratePct":110`, "M220 S110"},
		{`"setFlowratePct":105`, "M221 S105"},
		{`"modelFanPct":100`, "M106 P0 S255 F1"},
		{`"caseFanPct":40`, "M106 P1 S102 F1"},
		{`"auxiliaryFanPct":50`, "M106 P2 S127 F1"},
		{`"led":1`, "SET_PIN PIN=LED VALUE=1.00"},
		{`"nozzleTemp2":301`, ""},
		{`"boxTemp2":66`, ""},
		{`"setFlowratePct":201`, ""},
		{`"modelFanPct":true`, ""},
		{`"led":2`, "SET_PIN PIN=LED VALUE=0.02"},
		{`"led":100`, "SET_PIN PIN=LED VALUE=1.00"},
		{`"led":101`, ""},
	} {
		t.Run(test.param, func(t *testing.T) {
			body := fmt.Sprintf(`{"method":"set","params":{%s}}`, test.param)
			_, response, _ := d.dispatch(context.Background(), fmt.Sprintf("%s%d", requestPrefix, i+1), false, []byte(body))
			if string(response) != string(controlReply(test.script != "")) {
				t.Fatalf("reply: %s", response)
			}
			select {
			case got := <-scripts:
				if got != test.script {
					t.Errorf("script: got %q; want %q", got, test.script)
				}
			default:
				if test.script != "" {
					t.Errorf("no script received; wanted %q", test.script)
				}
			}
		})
	}
}

func TestPeripheralStatus(t *testing.T) {
	var status map[string]json.RawMessage
	err := json.Unmarshal([]byte(`{
		"gcode_move":{"speed_factor":1.1,"extrude_factor":1.05,"gcode_position":[1,2,3]},
		"gcode_macro PRINTER_PARAM":{"fan0_min":51,"fan1_min":0},
		"output_pin fan0":{"value":0.6},"output_pin fan1":{"value":0.75},"output_pin fan2":{"value":null},
		"output_pin LED":{"value":1}
	}`), &status)
	if err != nil {
		t.Fatal(err)
	}
	attrs, telemetry := make(map[string]any), make(map[string]int)
	pins := peripheralQuery(make(map[string][]string), "stock-k2")
	reportPeripherals(status, pins, attrs, telemetry)
	if telemetry["curFeedratePct"] != 110 || telemetry["curFlowratePct"] != 105 ||
		attrs["modelFanPct"] != 50 || attrs["caseFanPct"] != 75 || attrs["led_state"] != 1 ||
		attrs["auxiliaryFanPct"] != nil {
		t.Fatalf("attributes: %v; telemetry: %v", attrs, telemetry)
	}
	if got := peripheralCommand("native-k2", "auxiliaryFanPct", 50); got != "SET_FAN_SPEED FAN=auxiliary_fan SPEED=0.50" {
		t.Errorf("native auxiliary fan command: %s", got)
	}
}
