package main

import (
	"context"
	"errors"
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
		"model": "F008", "sn": "K2U-020000000001", "deviceSn": "K2U-020000000001", "productionSn": "K2U-020000000001", "factorySn": "K2U-020000000001", "macAddress": "02:00:00:00:00:01",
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
		name, state          string
		code, progress, feed int
		operation            string
	}{
		{"active", "printing", 1, 67, 1, `{"kind":"load","state":"running"}`},
		{"paused", "paused", 5, 67, 11, `{"kind":"unload","state":"running"}`},
		{"complete", "complete", 2, 100, 0, `{"kind":"unload","state":"failed"}`},
		{"idle", "standby", 0, 0, 0, `null`},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/printer/objects/query" ||
					r.URL.Query().Get(chamber) != "temperature,target" || r.URL.Query().Get("box") != nativeCFSFields+",operation,filament_detected,"+nativeRFIDFields {
					t.Error("unexpected Moonraker query")
				}
				fmt.Fprintf(w, `{"result":{"status":{
					"webhooks":{"state":"ready"},
					"print_stats":{"state":%q,"filename":"fixture.gcode","print_duration":45.5,"info":{"current_layer":7}},
					"virtual_sdcard":{"progress":0.67},
					"extruder":{"temperature":199.7,"target":210},
					"heater_bed":{"temperature":60,"target":60},
					"heater_generic chamber_heater":{"temperature":39,"target":40},
					"box":{"api_version":1,"api_revision":6,"data_ready":true,"driver_ready":true,
					       "runout_swap_enabled":true,"filament_detected":%t,"operation":%s}
				}}}`, test.state, test.feed != 0, test.operation)
			}))
			defer server.Close()
			backend, err := newMoonraker(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			attrs, telemetry, err := snapshot(context.Background(), backend, chamber, registration.ControlConfig{NativeCFS: true})
			if err != nil {
				t.Fatal(err)
			}
			detector := 1
			if test.feed != 0 {
				detector = 0
			}
			if attrs["materialDetector1"] != detector || attrs["state"] != test.code || attrs["connect"] != 1 || attrs["feedState"] != test.feed || attrs["nozzleTemp2"] != 210 ||
				attrs["boxTemp2"] != 40 || telemetry["printProgress"] != test.progress ||
				telemetry["printJobTime"] != 45 || telemetry["nozzleTemp"] != 199 || telemetry["boxTemp"] != 39 {
				t.Errorf("unexpected snapshot: %v, %v", attrs, telemetry)
			}
		})
	}
}

func TestBackendReadinessRejectsUnavailableCloudStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("box") != "" {
			http.Error(w, "unsupported box query", http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"result":{"status":{"webhooks":{"state":"ready"}}}}`)
	}))
	defer server.Close()
	cfg := registration.Config{
		MoonrakerURL: server.URL,
		Printer:      registration.PrinterConfig{Controls: registration.ControlConfig{NativeCFS: true}},
	}
	if err := checkMoonraker(context.Background(), cfg); err == nil || err.Error() != "Moonraker rejected the object query" {
		t.Fatalf("readiness check did not identify the rejected Cloud status query: %v", err)
	}
}

func TestSnapshotDistinguishesUnavailableFromInvalid(t *testing.T) {
	for _, fixture := range []struct {
		name, body  string
		httpStatus  int
		unavailable bool
	}{
		{"service unavailable", "", 503, true},
		{"Klipper startup", `{"result":{"status":{"webhooks":{"state":"startup"}}}}`, 200, true},
		{"Klipper shutdown", `{"result":{"status":{"webhooks":{"state":"shutdown"}}}}`, 200, true},
		{"Klipper error", `{"result":{"status":{"webhooks":{"state":"error"}}}}`, 200, true},
		{"unknown state", `{"result":{"status":{"webhooks":{"state":"unknown"}}}}`, 200, false},
		{"missing status", `{"result":{}}`, 200, false},
		{"malformed JSON", `{`, 200, false},
		{"query rejected", "", 400, false},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(fixture.httpStatus)
				fmt.Fprint(w, fixture.body)
			}))
			defer server.Close()
			backend, err := newMoonraker(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			attrs, telemetry, err := snapshot(context.Background(), backend, "", registration.ControlConfig{})
			if attrs != nil || telemetry != nil || err == nil || errors.Is(err, errMoonrakerUnavailable) != fixture.unavailable {
				t.Fatalf("snapshot = %v, %v, %v, want an error with unavailable=%t", attrs, telemetry, err, fixture.unavailable)
			}
		})
	}
}

func TestSnapshotRejectsIncompleteJobMetadata(t *testing.T) {
	for _, job := range []string{
		`{"state":"standby","print_duration":0}`,
		`{"state":"standby","filename":"","print_duration":0,"info":{"current_layer":-1}}`,
		`{"state":"standby","filename":"","print_duration":0,"info":{"current_layer":2147483648}}`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"result":{"status":{"webhooks":{"state":"ready"},"print_stats":%s,"virtual_sdcard":{"progress":0},"extruder":{"temperature":24,"target":0},"heater_bed":{"temperature":25,"target":0}}}}`, job)
		}))
		backend, err := newMoonraker(server.URL)
		if err != nil {
			server.Close()
			t.Fatal(err)
		}
		attrs, telemetry, err := snapshot(context.Background(), backend, "", registration.ControlConfig{})
		server.Close()
		if err == nil || attrs != nil || telemetry != nil {
			t.Fatalf("malformed job produced status: %v, %v, %v", attrs, telemetry, err)
		}
	}
}

func TestNativeSnapshotReportsLocalPrintActivity(t *testing.T) {
	for _, scenario := range []struct {
		state string
		want  int
	}{{"printing", 1}, {"paused", 1}, {"standby", 0}, {"complete", 0}, {"error", 0}, {"cancelled", 0}} {
		t.Run(scenario.state, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"result":{"status":{
					"webhooks":{"state":"ready"},
					"print_stats":{"state":%q,"filename":"fixture.gcode","print_duration":20},
					"virtual_sdcard":{"progress":0.2},
					"extruder":{"temperature":24,"target":0},
					"heater_bed":{"temperature":25,"target":0},
					"fan":{"speed":0},"temperature_fan chamber_exhaust_fans":{"speed":0},
					"fan_generic auxiliary_fan":{"speed":0},"output_pin chamber_led":{"value":0},
					"box":{"api_version":1}
				}}}`, scenario.state)
			}))
			defer server.Close()
			backend, err := newMoonraker(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			attrs, telemetry, err := snapshot(context.Background(), backend, "", registration.ControlConfig{BackendProfile: "k2-unlocked"})
			remaining, present := telemetry["printLeftTime"]
			if !present || remaining != scenario.want*80 {
				t.Fatalf("printLeftTime=%d, want %d", remaining, scenario.want*80)
			}
			flag, present := telemetry["mcu_is_print"]
			if err != nil || attrs["mcu_is_print"] != scenario.want || !present || flag != scenario.want {
				t.Fatalf("mcu_is_print attribute=%v, telemetry=%v, want %v; snapshot error: %v", attrs["mcu_is_print"], telemetry, scenario.want, err)
			}
		})
	}
}
