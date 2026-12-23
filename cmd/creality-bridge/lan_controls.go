package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	cfg.Printer.Controls.MaxSpeedPercent, cfg.Printer.Controls.MaxFlowPercent = limits["gcode_macro _k2_override_limits"].overrideLimits()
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
	case "modifyMaterial":
		switch status["state"] {
		case 0, 2, 4:
		default:
			return false
		}
		return lanModifyMaterial(ctx, &dispatcher, raw)
	case "boxConfig":
		known, _ := status["boxConfig"].(map[string]int)
		changed, value, valid := lanCFSSettingChange(raw, known)
		return valid && (changed == "" || dispatcher.setting(ctx, changed, strconv.Itoa(value)))
	}
	return false
}

func (l *lanService) motion(ctx context.Context, key string, raw json.RawMessage) bool {
	return l.motionResult(ctx, key, raw) == nil
}

func (l *lanService) motionReply(ctx context.Context, key string, raw json.RawMessage) map[string]any {
	l.mu.Lock()
	connected := l.status["connect"] == 1
	l.mu.Unlock()
	if !connected {
		return lanFailure(400, "LAN motion is unavailable")
	}
	if err := l.motionResult(ctx, key, raw); err != nil {
		if errors.Is(err, errActionUncertain) {
			return lanFailure(504, "Command result unknown; check printer state before retrying")
		}
		return lanFailure(400, "LAN motion rejected")
	}
	l.requestStatusRefresh(false)
	return nil
}

type lanMotionStatus struct {
	readiness
	Print  struct{ State string } `json:"print_stats"`
	Motion struct {
		Position []float64 `json:"gcode_position"`
		Absolute bool      `json:"absolute_coordinates"`
	} `json:"gcode_move"`
}

func (l *lanService) motionResult(ctx context.Context, key string, raw json.RawMessage) error {
	var command string
	if key == "autohome" && string(raw) == "0" {
		command = ""
	} else if json.Unmarshal(raw, &command) != nil {
		return errors.New("LAN motion rejected")
	}
	if key == "autohome" && command != "" && command != "X Y" && command != "Z" {
		return errors.New("LAN motion rejected")
	}
	var match []string
	if key == "setPosition" {
		match = lanAxisMove.FindStringSubmatch(command)
		if match == nil || (match[1] == "Z") != (match[3] == "600") {
			return errors.New("LAN motion rejected")
		}
	}
	var status lanMotionStatus
	if l.backend.query(ctx, url.Values{"webhooks": {"state"}, "print_stats": {"state"},
		"gcode_move": {"gcode_position,absolute_coordinates"}}, &status) != nil ||
		status.Webhooks.State != "ready" {
		return errors.New("LAN motion rejected")
	}
	switch status.Print.State {
	case "standby", "complete", "cancelled":
	default:
		return errors.New("LAN motion rejected")
	}
	if key == "autohome" {
		return l.backend.script(ctx, strings.TrimSpace("G28 "+command))
	}
	if !status.Motion.Absolute || len(status.Motion.Position) < 3 {
		return errors.New("LAN motion rejected")
	}
	delta, _ := strconv.ParseFloat(match[2], 64)
	if delta == 0 || delta < -100 || delta > 100 {
		return errors.New("LAN motion rejected")
	}
	axis := strings.IndexByte("XYZ", match[1][0])
	position := status.Motion.Position[axis] + delta
	return l.backend.script(ctx, fmt.Sprintf("G0 %s%.3f F%s", match[1], position, match[3]))
}

func lanModifyMaterial(ctx context.Context, d *rpcDispatcher, raw json.RawMessage) bool {
	var request struct {
		BoxID, ID                  *int
		Vendor, Name, Type, Color  *string
		MinTemp, MaxTemp, Pressure json.RawMessage
	}
	if json.Unmarshal(raw, &request) != nil || request.BoxID == nil {
		return false
	}
	id := request.ID
	if id == nil || *id < 0 || *id > 3 || *request.BoxID < 0 || *request.BoxID > 4 ||
		(*request.BoxID == 0 && *id != 0) {
		return false
	}
	slot := "R1A"
	if *request.BoxID != 0 {
		slot = fmt.Sprintf("T%d%c", *request.BoxID, 'A'+*id)
	}
	params := map[string]json.RawMessage{"cId": lanJSON(slot)}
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
			value = lanJSON("")
		} else if value[0] != '"' {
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
	return d.cfsCommand(ctx, params)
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
