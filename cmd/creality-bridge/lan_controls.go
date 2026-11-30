package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var lanAxisMove = regexp.MustCompile(`^([XYZ])(-?(?:0|[1-9][0-9]{0,2})(?:\.[0-9]{1,3})?) F(600|3000)$`)
var lanFanSpeed = regexp.MustCompile(`^M106 P([012]) S(0|[1-9][0-9]{0,2})$`)

var lanSettingKeys = map[string]string{
	"nozzleTempControl": "nozzleTemp2", "boxTempControl": "boxTemp2", "lightSw": "led",
	"setFeedratePct": "setFeedratePct", "setFlowratePct": "setFlowratePct",
}

func (l *lanService) control(ctx context.Context, key string, raw json.RawMessage) bool {
	cfg := l.cfg
	l.mu.Lock()
	status := l.status
	limits := l.limits
	l.mu.Unlock()
	if status["connect"] != 1 {
		return false
	}
	profile := selectedBackend(cfg.Printer.Controls)
	cfg.ChamberHeater = configuredChamber(limits, profile.Heaters["chamber"])
	if l.cfg.ChamberHeater != "" {
		cfg.ChamberHeater = l.cfg.ChamberHeater
	}
	cfg.Printer.Controls.MaxSpeedPercent, cfg.Printer.Controls.MaxFlowPercent = profile.overrideLimits(limits)
	cfg.Printer.Controls.NativeCFS = profile.CFSSchema == "native-v1"
	dispatcher := rpcDispatcher{cfg: cfg, backend: l.backend}
	raw = bytes.TrimSpace(raw)
	if setting := lanSettingKeys[key]; setting != "" {
		if key == "lightSw" && string(raw) != "0" && string(raw) != "1" {
			return false
		}
		return dispatcher.setting(ctx, setting, string(raw))
	}
	switch key {
	case "bedTempControl":
		var target struct{ Num, Val *int }
		if json.Unmarshal(raw, &target) != nil || target.Num == nil || *target.Num != 0 || target.Val == nil {
			return false
		}
		return dispatcher.setting(ctx, "bedTemp2", strconv.Itoa(*target.Val))
	case "fan", "fanCase", "fanAuxiliary":
		if string(raw) != "0" && string(raw) != "1" {
			return false
		}
		setting := map[string]string{"fan": "modelFanPct", "fanCase": "caseFanPct", "fanAuxiliary": "auxiliaryFanPct"}[key]
		return dispatcher.setting(ctx, setting, map[string]string{"0": "0", "1": "100"}[string(raw)])
	case "gcodeCmd":
		var command string
		if json.Unmarshal(raw, &command) != nil {
			return false
		}
		match := lanFanSpeed.FindStringSubmatch(command)
		if match == nil {
			return false
		}
		slot, _ := strconv.Atoi(match[1])
		pwm, _ := strconv.Atoi(match[2])
		return pwm <= 255 && dispatcher.setting(ctx, fanStatusKeys[slot], strconv.Itoa((pwm*100+127)/255))
	case "autohome", "setPosition":
		return l.motion(ctx, key, raw)
	case "feedInOrOut", "refreshBox", "modifyMaterial":
		switch status["state"] {
		case 0, 2, 4:
		default:
			return false
		}
		if profile.CFSSchema == "openklipper" {
			return l.openCFSFeed(ctx, key, raw)
		}
		return lanCFSControl(ctx, &dispatcher, key, raw)
	case "boxConfig":
		if profile.CFSSchema == "openklipper" {
			known, idle := l.openRefillConfig(ctx)
			changed, value, valid := lanCFSSettingChange(raw, known)
			return valid && idle && (changed == "" || l.backend.script(ctx,
				fmt.Sprintf("SET_GCODE_VARIABLE MACRO=_RUNOUT_REFILL VARIABLE=enabled VALUE=%d", value)) == nil)
		}
		known, _ := status["boxConfig"].(map[string]int)
		changed, value, valid := lanCFSSettingChange(raw, known)
		return valid && (changed == "" || dispatcher.setting(ctx, changed, strconv.Itoa(value)))
	}
	return false
}

func (l *lanService) motion(ctx context.Context, key string, raw json.RawMessage) bool {
	var command string
	if key == "autohome" && string(raw) == "0" {
		command = ""
	} else if json.Unmarshal(raw, &command) != nil {
		return false
	}
	if key == "autohome" && command != "" && command != "X Y" && command != "Z" {
		return false
	}
	var match []string
	if key == "setPosition" {
		match = lanAxisMove.FindStringSubmatch(command)
		if match == nil || (match[1] == "Z") != (match[3] == "600") {
			return false
		}
	}
	var status struct {
		readiness
		Print  struct{ State string } `json:"print_stats"`
		Motion struct {
			Position []float64 `json:"gcode_position"`
			Absolute bool      `json:"absolute_coordinates"`
		} `json:"gcode_move"`
	}
	if l.backend.query(ctx, url.Values{"webhooks": {"state"}, "print_stats": {"state"},
		"gcode_move": {"gcode_position,absolute_coordinates"}}, &status) != nil ||
		status.Webhooks.State != "ready" {
		return false
	}
	switch status.Print.State {
	case "standby", "complete", "cancelled":
	default:
		return false
	}
	if key == "autohome" {
		return l.backend.script(ctx, strings.TrimSpace("G28 "+command)) == nil
	}
	if !status.Motion.Absolute || len(status.Motion.Position) < 3 {
		return false
	}
	delta, _ := strconv.ParseFloat(match[2], 64)
	if delta == 0 || delta < -100 || delta > 100 {
		return false
	}
	axis := strings.IndexByte("XYZ", match[1][0])
	position := status.Motion.Position[axis] + delta
	return l.backend.script(ctx, fmt.Sprintf("G0 %s%.3f F%s", match[1], position, match[3])) == nil
}

func lanCFSControl(ctx context.Context, d *rpcDispatcher, key string, raw json.RawMessage) bool {
	var request struct {
		BoxID, MaterialID, ID, IsFeed *int
		Vendor, Name, Type, Color     *string
		MinTemp, MaxTemp, Pressure    json.RawMessage
	}
	if json.Unmarshal(raw, &request) != nil || request.BoxID == nil {
		return false
	}
	id := request.MaterialID
	if key == "modifyMaterial" {
		id = request.ID
	}
	if id == nil || *id < 0 || *id > 3 || *request.BoxID < 0 || *request.BoxID > 4 ||
		(*request.BoxID == 0 && *id != 0) {
		return false
	}
	slot := "R1A"
	if *request.BoxID != 0 {
		slot = fmt.Sprintf("T%d%c", *request.BoxID, 'A'+*id)
	}
	params := map[string]json.RawMessage{"cId": lanJSON(slot)}
	switch key {
	case "feedInOrOut":
		if request.IsFeed == nil || (*request.IsFeed != 0 && *request.IsFeed != 1) {
			return false
		}
		params["feed"] = lanJSON(*request.IsFeed)
	case "refreshBox":
		params["cRFIDRefresh"] = lanJSON(1)
	case "modifyMaterial":
		for name, value := range map[string]*string{
			"cBrandName": request.Vendor, "name": request.Name, "filamentType": request.Type, "filamentsColor": request.Color,
		} {
			if value == nil {
				return false
			}
			if name == "filamentsColor" && len(*value) == 8 && strings.HasPrefix(*value, "#0") {
				*value = "#FF" + (*value)[2:]
			}
			params[name] = lanJSON(*value)
		}
		for name, value := range map[string]json.RawMessage{
			"nozzleTempMin": request.MinTemp, "nozzleTempMax": request.MaxTemp, "cPressureAdvance": request.Pressure,
		} {
			if len(value) == 0 || string(value) == "null" {
				return false
			}
			if value[0] != '"' {
				number, err := strconv.ParseFloat(string(value), 64)
				if err != nil || number < 0 || number > 500 {
					return false
				}
				value = lanJSON(strconv.FormatFloat(number, 'f', 6, 64))
			}
			params[name] = value
		}
		// Creality Print clears the numeric hints when resetting the slot.
		if request.Type != nil && *request.Type == "" && *request.Color == "" {
			for _, field := range []string{"nozzleTempMin", "nozzleTempMax", "cPressureAdvance"} {
				params[field] = lanJSON("")
			}
		}
	}
	return d.cfsCommand(ctx, params)
}

func (l *lanService) openCFSFeed(ctx context.Context, key string, raw json.RawMessage) bool {
	if key != "feedInOrOut" {
		return false
	}
	var request struct{ BoxID, MaterialID, IsFeed *int }
	if json.Unmarshal(raw, &request) != nil || request.BoxID == nil || request.MaterialID == nil ||
		request.IsFeed == nil || (*request.IsFeed != 0 && *request.IsFeed != 1) ||
		*request.BoxID < 0 || *request.BoxID > 1 || *request.MaterialID < 0 || *request.MaterialID > 3 ||
		(*request.BoxID == 0 && *request.MaterialID != 0) {
		return false
	}
	var state struct {
		readiness
		openCFS
		Job    struct{ State string } `json:"print_stats"`
		Sensor struct {
			Detected *bool `json:"filament_detected"`
		} `json:"filament_switch_sensor filament_sensor"`
	}
	if l.backend.query(ctx, url.Values{
		"webhooks": {"state"}, "print_stats": {"state"}, "k2_cfs": {openCFSFields},
		"hark_cfs_slots": {"slots"}, "filament_switch_sensor filament_sensor": {"filament_detected"},
	}, &state) != nil || state.Webhooks.State != "ready" || state.Sensor.Detected == nil {
		return false
	}
	switch state.Job.State {
	case "standby", "complete", "cancelled":
	default:
		return false
	}
	var command string
	switch {
	case *request.IsFeed == 0 && state.Box.ActiveSlot != "":
		command = "CFS_UNLOAD_ACTIVE CONFIRM=1"
	case *request.IsFeed == 0 && *state.Sensor.Detected:
		command = "UNLOAD_FILAMENT"
	case *request.IsFeed == 1 && *request.BoxID == 0:
		if state.Box.ActiveSlot == "" && *state.Sensor.Detected && state.Profile.Slots["E"].Type != "" {
			command = "LOAD_FILAMENT"
		}
	case *request.IsFeed == 1:
		slot := string(rune('A' + *request.MaterialID))
		loaded := state.Profile.Slots[slot].Loaded
		if state.Box.Online != nil && *state.Box.Online && loaded != nil && *loaded &&
			(!*state.Sensor.Detected || state.Box.ActiveSlot != "") {
			command = "CFS_LOAD_SLOT SLOT=" + slot + " CONFIRM=1"
		}
	}
	if command == "" {
		return false
	}
	// Start readbacks even if Moonraker is still waiting for the command
	// response. A timeout leaves the outcome unknown, so never resend it.
	l.requestStatusRefresh(true)
	return l.backend.script(ctx, command) == nil
}

func (l *lanService) openRefillConfig(ctx context.Context) (map[string]int, bool) {
	var state struct {
		readiness
		Job    struct{ State string }     `json:"print_stats"`
		Refill map[string]json.RawMessage `json:"gcode_macro _RUNOUT_REFILL"`
	}
	if l.backend.query(ctx, url.Values{"webhooks": {"state"}, "print_stats": {"state"},
		"gcode_macro _RUNOUT_REFILL": {"enabled"}}, &state) != nil || state.Webhooks.State != "ready" {
		return nil, false
	}
	var value int
	switch string(state.Refill["enabled"]) {
	case "1", "1.0", "true":
		value = 1
	case "0", "0.0", "false":
	default:
		return nil, false
	}
	return map[string]int{"autoRefill": value},
		state.Job.State == "standby" || state.Job.State == "complete" || state.Job.State == "cancelled"
}

func lanCFSSettingChange(raw json.RawMessage, known map[string]int) (string, int, bool) {
	var settings map[string]int
	if json.Unmarshal(raw, &settings) != nil || len(settings) == 0 || len(known) == 0 {
		return "", 0, false
	}
	var changed string
	for key, value := range settings {
		old, ok := known[key]
		if (value != 0 && value != 1) || (!ok && value != 0) {
			return "", 0, false
		}
		if !ok || old == value {
			continue
		}
		if changed != "" || (key != "autoRefill" && key != "cAutoFeed" && key != "cSelfTest") {
			return "", 0, false
		}
		changed = key
	}
	return changed, settings[changed], true
}

func lanJSON(value any) json.RawMessage {
	raw, _ := json.Marshal(value)
	return raw
}
