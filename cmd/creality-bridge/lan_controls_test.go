package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func TestLANOpenKlipperCFSFeedAndRefill(t *testing.T) {
	var printing, refilling atomic.Bool
	var lastScript atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/printer/objects/query":
			state := "standby"
			if printing.Load() {
				state = "printing"
			}
			fmt.Fprintf(w, `{"result":{"status":{"webhooks":{"state":"ready"},"print_stats":{"state":%q},
			"k2_cfs":{"online":true,"active_slot":"A"},"hark_cfs_slots":{"slots":{"A":{"loaded":true}}},
			"filament_switch_sensor filament_sensor":{"filament_detected":true},
			"gcode_macro _RUNOUT_REFILL":{"enabled":%t}}}}`, state, refilling.Load())
		case "/printer/gcode/script":
			var request struct{ Script string }
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			lastScript.Store(request.Script)
			if request.Script == "SET_GCODE_VARIABLE MACRO=_RUNOUT_REFILL VARIABLE=enabled VALUE=1" {
				refilling.Store(true)
			}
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
	service := &lanService{backend: backend, status: map[string]any{"connect": 1, "state": 0},
		cfg: registration.Config{Printer: registration.PrinterConfig{
			BackendProfile: "k2-openklipper", Controls: registration.ControlConfig{BackendProfile: "k2-openklipper"},
		}},
	}
	ctx := context.Background()
	for _, check := range []struct{ raw, script string }{
		{`{"boxId":1,"materialId":0,"isFeed":1}`, "CFS_LOAD_SLOT SLOT=A CONFIRM=1"},
		{`{"boxId":1,"materialId":0,"isFeed":0}`, "CFS_UNLOAD_ACTIVE CONFIRM=1"},
	} {
		if !service.control(ctx, "feedInOrOut", json.RawMessage(check.raw)) || lastScript.Load() != check.script {
			t.Fatalf("expected to run %s, got %v", check.script, lastScript.Load())
		}
	}
	printing.Store(true)
	if service.control(ctx, "feedInOrOut", json.RawMessage(`{"boxId":1,"materialId":0,"isFeed":1}`)) {
		t.Fatal("accepted CFS feed while Moonraker was printing")
	}
	printing.Store(false)
	if !service.control(ctx, "boxConfig", json.RawMessage(`{"autoRefill":1,"cAutoFeed":0,"cSelfTest":0}`)) {
		t.Fatal("refill update was rejected")
	}
	if config, ok := service.openRefillConfig(ctx); !ok || config["autoRefill"] != 1 {
		t.Fatalf("refill readback = %v, %t", config, ok)
	}
}

func TestLANOpenKlipperChamberUsesSupervisor(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/printer/objects/query":
			fmt.Fprint(w, `{"result":{"status":{"webhooks":{"state":"ready"},"configfile":{"settings":{
				"heater_generic chamber_heater":{"max_temp":80},
				"hark_chamber":{"enable":true,"max_target":60}}}}}}`)
		case "/printer/gcode/script":
			var request struct{ Script string }
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Script != "CHAMBER_HEAT TARGET=45" {
				t.Errorf("unexpected chamber command: %q, %v", request.Script, err)
			}
			calls.Add(1)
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
	service := &lanService{backend: backend, status: map[string]any{"connect": 1},
		cfg: registration.Config{Printer: registration.PrinterConfig{
			BackendProfile: "k2-openklipper", Controls: registration.ControlConfig{BackendProfile: "k2-openklipper"},
		}},
	}
	ctx := context.Background()
	service.limits = configuredBackendLimits(ctx, backend)
	if service.control(ctx, "boxTempControl", json.RawMessage("61")) ||
		!service.control(ctx, "boxTempControl", json.RawMessage("45")) || calls.Load() != 1 {
		t.Fatalf("chamber command count = %d, want 1", calls.Load())
	}
	service.recordStatus("heater_generic chamber_heater", nil, nil, nil)
	if service.status["maxBoxTemp"] != 60 {
		t.Fatalf("LAN chamber limit = %v, want 60", service.status["maxBoxTemp"])
	}
}
