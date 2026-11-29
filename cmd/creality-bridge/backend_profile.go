package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

//go:embed profiles/*.json
var backendProfileFiles embed.FS

var errBackendProfileMismatch = errors.New("Moonraker does not match the configured backend profile")

type backendProfile struct {
	CFSSchema       string            `json:"cfs_schema"`
	CommandsProfile string            `json:"commands_profile"`
	Heaters         map[string]string `json:"heaters"`
	HeaterCommands  map[string]string `json:"heater_commands"`
	SpeedCommand    string            `json:"speed_command"`
	FlowCommand     string            `json:"flow_command"`
	FanAlias        string            `json:"fan_alias"`
	DefaultSpeed    int               `json:"default_max_speed_percent"`
	DefaultFlow     int               `json:"default_max_flow_percent"`
	FanObjects      [3]string         `json:"fan_objects"`
	FanField        string            `json:"fan_field"`
	FanCommands     [3]string         `json:"fan_commands"`
	LEDObject       string            `json:"led_object"`
	LEDCommand      string            `json:"led_command"`
}

var backendProfiles = loadBackendProfiles()

func loadBackendProfiles() map[string]backendProfile {
	profiles := make(map[string]backendProfile, 3)
	for _, name := range []string{"stock-k2", "k2-openklipper", "k2-unlocked"} {
		var profile backendProfile
		raw, err := backendProfileFiles.ReadFile("profiles/" + name + ".json")
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err != nil || decoder.Decode(&profile) != nil || !profile.hasRequiredMappings() {
			panic("invalid embedded backend profile: " + name)
		}
		profiles[name] = profile
	}
	return profiles
}

func (p backendProfile) hasRequiredMappings() bool {
	if p.CFSSchema == "" || p.CommandsProfile == "" || p.FanField == "" ||
		p.LEDObject == "" || p.LEDCommand == "" || p.SpeedCommand == "" || p.FlowCommand == "" {
		return false
	}
	for _, key := range []string{"nozzle", "bed", "chamber"} {
		if p.Heaters[key] == "" || p.HeaterCommands[key] == "" {
			return false
		}
	}
	for i, name := range p.FanObjects {
		if name == "" || p.FanCommands[i] == "" {
			return false
		}
	}
	return true
}

func selectedBackend(controls registration.ControlConfig) backendProfile {
	if controls.BackendProfile != "" {
		return backendProfiles[controls.BackendProfile]
	}
	switch controls.PeripheralProfile {
	case "stock-k2":
		return backendProfiles["stock-k2"]
	case "native-k2":
		return backendProfiles["k2-unlocked"]
	}
	return backendProfile{
		Heaters:        backendProfiles["k2-unlocked"].Heaters,
		HeaterCommands: backendProfiles["k2-unlocked"].HeaterCommands,
		SpeedCommand:   backendProfiles["k2-unlocked"].SpeedCommand,
		FlowCommand:    backendProfiles["k2-unlocked"].FlowCommand,
	}
}

func (p backendProfile) matches(status map[string]json.RawMessage) bool {
	for _, name := range p.FanObjects {
		if _, present := numbers(status[name])[p.FanField]; !present {
			return false
		}
	}
	if _, present := numbers(status[p.LEDObject])["value"]; !present {
		return false
	}
	var box struct {
		Version *int `json:"api_version"`
		Enable  *int
	}
	_ = json.Unmarshal(status["box"], &box)
	switch p.CFSSchema {
	case "stock-t1":
		return box.Enable != nil && box.Version == nil
	case "native-v1":
		return box.Version != nil && *box.Version == 1
	case "openklipper":
		var cfs openCFSStatus
		var slots struct {
			Slots    json.RawMessage
			Revision *int
		}
		return box.Version == nil && json.Unmarshal(status["k2_cfs"], &cfs) == nil && cfs.Fitted != nil &&
			json.Unmarshal(status["hark_cfs_slots"], &slots) == nil && (slots.Revision != nil || len(slots.Slots) > 0 && string(slots.Slots) != "null")
	default:
		return false
	}
}

func (p backendProfile) peripheralCommand(key string, value int) string {
	if value < 0 || value > 100 || p.FanField == "" {
		return ""
	}
	ratio := float64(value) / 100
	if key == "led" {
		if value == 1 {
			ratio = 1
		}
		return fmt.Sprintf(p.LEDCommand, ratio)
	}
	key = p.fanStatusKey(key)
	for i, name := range [3]string{"modelFanPct", "caseFanPct", "auxiliaryFanPct"} {
		if key == name {
			format := p.FanCommands[i]
			if strings.HasSuffix(format, "%d") || strings.Contains(format, "%d ") {
				return fmt.Sprintf(format, int(ratio*255))
			}
			return fmt.Sprintf(format, ratio)
		}
	}
	return ""
}

func (p backendProfile) fanStatusKey(key string) string {
	if key != "fan" {
		return key
	}
	if p.FanAlias != "" {
		return p.FanAlias
	}
	return fanStatusKeys[0]
}

func (p backendProfile) overrideLimits(settings map[string]backendLimits) (speed, flow int) {
	if limits, ok := settings["gcode_macro _k2_override_limits"]; ok {
		return limits.overrideLimits()
	}
	return p.DefaultSpeed, p.DefaultFlow
}
