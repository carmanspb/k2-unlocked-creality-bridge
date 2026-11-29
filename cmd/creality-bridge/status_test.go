package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func TestDeviceDeclaration(t *testing.T) {
	report := declaration(registration.Config{
		Printer: registration.PrinterConfig{
			Model: "K2 Plus", MAC: "020000000001", IP: "192.0.2.10", FirmwareVersion: "1.1.8.0",
		},
	})
	for field, expected := range map[string]any{
		"model": "F008", "sn": "K2U-020000000001", "macAddress": "02:00:00:00:00:01",
		"netIP": "192.0.2.10", "printerVersion": "1.1.8.0", "modelVersion": "1.1.8.0", "camera": 0,
	} {
		if report[field] != expected {
			t.Errorf("%s = %v; want %v", field, report[field], expected)
		}
	}
}

func TestMoonrakerSnapshot(t *testing.T) {
	const chamber = "heater_generic chamber_heater"
	for _, test := range []struct {
		name, state    string
		code, progress int
	}{
		{"active", "printing", 1, 67},
		{"paused", "paused", 5, 67},
		{"complete", "complete", 2, 100},
		{"idle", "standby", 0, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/printer/objects/query" ||
					r.URL.Query().Get(chamber) != "temperature,target" {
					t.Error("unexpected Moonraker query")
				}
				fmt.Fprintf(w, `{"result":{"status":{
					"webhooks":{"state":"ready"},
					"print_stats":{"state":%q,"filename":"fixture.gcode","print_duration":45.5,"info":{"current_layer":7}},
					"virtual_sdcard":{"progress":0.67},
					"extruder":{"temperature":199.7,"target":210},
					"heater_bed":{"temperature":60,"target":60},
					"heater_generic chamber_heater":{"temperature":39,"target":40}
				}}}`, test.state)
			}))
			defer server.Close()
			backend, err := newMoonraker(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			attrs, telemetry, err := snapshot(context.Background(), backend, chamber, registration.ControlConfig{})
			if err != nil {
				t.Fatal(err)
			}
			if attrs["state"] != test.code || attrs["connect"] != 1 || attrs["nozzleTemp2"] != 210 ||
				attrs["boxTemp2"] != 40 || telemetry["printProgress"] != test.progress ||
				telemetry["printJobTime"] != 45 || telemetry["nozzleTemp"] != 199 || telemetry["boxTemp"] != 39 {
				t.Errorf("unexpected snapshot: %v, %v", attrs, telemetry)
			}
		})
	}
}
