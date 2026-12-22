package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strings"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

var fanStatusKeys = [...]string{"modelFanPct", "caseFanPct", "auxiliaryFanPct"}

func (d *rpcDispatcher) requestFanReadback(key string) {
	for index, field := range fanStatusKeys {
		if key == field {
			d.fanReadbacks.Or(1 << index)
			return
		}
	}
}

func (d *rpcDispatcher) addFanReadback(pending uint32, attributes, changed map[string]any) {
	if pending == 0 {
		return
	}
	for index, field := range fanStatusKeys {
		bit := uint32(1 << index)
		if pending&bit != 0 {
			if value, ok := attributes[field]; ok {
				changed[field] = value
			} else {
				d.fanReadbacks.Or(bit)
			}
		}
	}
}

type peripheralObjects struct {
	fans     [3]string
	fanField string
	led      string
}

func peripheralQuery(objects url.Values, profile string) peripheralObjects {
	return selectedBackend(registration.ControlConfig{PeripheralProfile: profile}).queryPeripherals(objects)
}

func (p backendProfile) queryPeripherals(objects url.Values) peripheralObjects {
	pins := peripheralObjects{p.FanObjects, p.FanField, p.LEDObject}
	if pins.fanField == "" {
		return pins
	}
	if pins.fanField == "value" {
		objects.Set("gcode_macro PRINTER_PARAM", "fan0_min,fan1_min,fan2_min")
	}
	for _, fan := range pins.fans {
		objects.Set(fan, pins.fanField)
	}
	objects.Set(pins.led, "value")
	return pins
}

func reportPeripherals(status map[string]json.RawMessage, pins peripheralObjects, attrs map[string]any, telemetry map[string]int) {
	var toolhead struct {
		HomedAxes string `json:"homed_axes"`
	}
	if json.Unmarshal(status["toolhead"], &toolhead) == nil {
		for i, axis := range "xyz" {
			if strings.ContainsRune(toolhead.HomedAxes, axis) {
				telemetry["_lanHomedAxes"] |= 1 << i
			}
		}
	}
	var motion struct {
		Position []*float64 `json:"gcode_position"`
	}
	if json.Unmarshal(status["gcode_move"], &motion) == nil && len(motion.Position) >= 3 {
		x, y, z := motion.Position[0], motion.Position[1], motion.Position[2]
		if x != nil && y != nil && z != nil && math.Abs(*x) <= 100000 && math.Abs(*y) <= 100000 && math.Abs(*z) <= 100000 {
			attrs["curPosition"] = fmt.Sprintf("X:%.2f Y:%.2f Z:%.2f", *x, *y, *z)
		}
	}
	move := numbers(status["gcode_move"])
	if value, ok := move["speed_factor"]; ok && value >= 0 && value <= 100 {
		telemetry["curFeedratePct"] = int(value*100 + 1e-9)
	}
	if value, ok := move["extrude_factor"]; ok && value > 0 && value <= 100 {
		telemetry["curFlowratePct"] = int(value*100 + .5)
	}
	if pins.fanField == "" {
		return
	}
	minimums := numbers(status["gcode_macro PRINTER_PARAM"])
	for i, field := range fanStatusKeys {
		ratio, ok := numbers(status[pins.fans[i]])[pins.fanField]
		if !ok || ratio < 0 || ratio > 1 {
			continue
		}
		var minimum float64
		if pins.fanField == "value" {
			minimum, ok = minimums[[3]string{"fan0_min", "fan1_min", "fan2_min"}[i]]
			if !ok || minimum < 0 || minimum >= 255 || minimum != float64(int(minimum)) {
				continue
			}
		}
		pwm := max(ratio*255-minimum, 0)
		attrs[field] = int(pwm/(255-minimum)*100 + .5)
	}
	if led, ok := numbers(status[pins.led])["value"]; ok && (led == 0 || led == 1) {
		attrs["led_state"] = int(led)
	}
}

func numbers(raw json.RawMessage) map[string]float64 {
	var data map[string]json.RawMessage
	if json.Unmarshal(raw, &data) != nil {
		return nil
	}
	result := make(map[string]float64, len(data))
	for key, field := range data {
		var value *float64
		if json.Unmarshal(field, &value) == nil && value != nil {
			result[key] = *value
		}
	}
	return result
}
