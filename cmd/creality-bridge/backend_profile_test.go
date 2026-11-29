package main

import (
	"context"
	"encoding/json"
	"net/url"
	"testing"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func TestEmbeddedBackendProfiles(t *testing.T) {
	stock := map[string]json.RawMessage{
		"output_pin fan0": json.RawMessage(`{"value":0}`), "output_pin fan1": json.RawMessage(`{"value":0}`),
		"output_pin fan2": json.RawMessage(`{"value":0}`), "output_pin LED": json.RawMessage(`{"value":1}`),
		"box": json.RawMessage(`{"enable":1}`),
	}
	open := map[string]json.RawMessage{
		"fan": json.RawMessage(`{"speed":0}`), "fan_generic auxiliary_fan": json.RawMessage(`{"speed":0}`),
		"fan_generic exhaust_fan": json.RawMessage(`{"speed":0}`), "output_pin chamber_led": json.RawMessage(`{"value":1}`),
		"k2_cfs": json.RawMessage(`{"fitted":true}`), "hark_cfs_slots": json.RawMessage(`{"slots":{}}`),
	}
	unlocked := map[string]json.RawMessage{
		"fan": json.RawMessage(`{"speed":0}`), "fan_generic auxiliary_fan": json.RawMessage(`{"speed":0}`),
		"temperature_fan chamber_exhaust_fans": json.RawMessage(`{"speed":0}`), "output_pin chamber_led": json.RawMessage(`{"value":1}`),
		"box": json.RawMessage(`{"api_version":1}`),
	}
	for _, test := range []struct {
		name, exhaustObject, exhaustCommand string
		status                              map[string]json.RawMessage
	}{
		{"stock-k2", "output_pin fan1", "M106 P1 S127 F1", stock},
		{"k2-openklipper", "fan_generic exhaust_fan", "M106 P1 S127", open},
		{"k2-unlocked", "temperature_fan chamber_exhaust_fans", "SET_TEMPERATURE_FAN_MANUAL_SPEED TEMPERATURE_FAN=chamber_exhaust_fans SPEED=0.50", unlocked},
	} {
		t.Run(test.name, func(t *testing.T) {
			for name, profile := range backendProfiles {
				if profile.matches(test.status) != (name == test.name) {
					t.Errorf("profile %s incorrectly matched fixture %s", name, test.name)
				}
			}
			p := selectedBackend(registration.ControlConfig{BackendProfile: test.name})
			objects := make(url.Values)
			p.queryPeripherals(objects)
			if objects.Get(test.exhaustObject) != p.FanField || p.peripheralCommand("caseFanPct", 50) != test.exhaustCommand {
				t.Fatal("unexpected exhaust fan mapping")
			}
			if p.Heaters["bed"] != "heater_bed" || p.HeaterCommands["bed"] != "M140 S%d" ||
				p.Heaters["nozzle"] != "extruder" || p.HeaterCommands["nozzle"] != "M104 S%d" ||
				p.Heaters["chamber"] != "heater_generic chamber_heater" ||
				p.HeaterCommands["chamber"] != "SET_HEATER_TEMPERATURE HEATER=%s TARGET=%d" {
				t.Fatal("unexpected heater mapping")
			}
		})
	}
}

func TestConfiguredBackendBlocksRPCBeforeVerification(t *testing.T) {
	d := rpcDispatcher{cfg: registration.Config{Printer: registration.PrinterConfig{BackendProfile: "k2-openklipper"}}}
	ctx := context.Background()
	body := []byte(`{"method":"set","params":{"pause":1}}`)
	_, reply, _ := d.dispatch(ctx, requestPrefix+"1", false, body)
	if string(reply) != string(controlReply(false)) || len(d.completed) != 0 {
		t.Fatalf("unverified backend returned %s", reply)
	}
}

func TestFanReadbackUsesReportedValue(t *testing.T) {
	var d rpcDispatcher
	d.requestFanReadback("modelFanPct")
	d.requestFanReadback("caseFanPct")
	changed := make(map[string]any)
	d.addFanReadback(d.fanReadbacks.Swap(0), map[string]any{"modelFanPct": 40, "auxiliaryFanPct": 55}, changed)
	if len(changed) != 1 || changed["modelFanPct"] != 40 {
		t.Fatalf("did not report the actual fan value: %v", changed)
	}
	clear(changed)
	d.addFanReadback(d.fanReadbacks.Swap(0), map[string]any{"modelFanPct": 40, "caseFanPct": 0}, changed)
	if len(changed) != 1 || changed["caseFanPct"] != 0 {
		t.Fatalf("missing fan did not report once available: %v", changed)
	}
}

func TestOpenKlipperFanAliasAndOverrideDefaults(t *testing.T) {
	profile := backendProfiles["k2-openklipper"]
	for property, want := range map[string]string{
		"fan": "M106 P1 S127", "caseFanPct": "M106 P1 S127",
		"modelFanPct": "M106 P0 S127", "auxiliaryFanPct": "M106 P2 S127",
	} {
		if got := profile.peripheralCommand(property, 50); got != want {
			t.Errorf("%s generated %q, want %q", property, got, want)
		}
	}
	if speed, flow := profile.overrideLimits(nil); speed != 200 || flow != 200 {
		t.Fatalf("unexpected OpenKlipper override defaults: %d, %d", speed, flow)
	}
	limits := map[string]backendLimits{"gcode_macro _k2_override_limits": {MaxSpeedPercent: 130}}
	if speed, flow := profile.overrideLimits(limits); speed != 130 || flow != 0 {
		t.Fatalf("backend limits should take precedence: %d, %d", speed, flow)
	}
}
