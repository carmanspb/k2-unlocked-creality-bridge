package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

func (d *rpcDispatcher) setting(ctx context.Context, key, raw string) bool {
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 || strconv.Itoa(value) != raw {
		return false
	}
	controls := d.cfg.Printer.Controls
	var script string
	switch key {
	case "cAutoFeed", "cSelfTest":
		if !controls.NativeCFS || controls.PeripheralProfile != "stock-k2" || value > 1 {
			return false
		}
		if _, supported := d.backend.cfsPreloadSettings(ctx)[key]; !supported {
			return false
		}
		if key == "cAutoFeed" {
			script = [2]string{"BOX_SET_PRE_LOADING ACTION=CLOSE", "BOX_SET_PRE_LOADING ACTION=OPEN"}[value]
		} else {
			script = [2]string{"BOX_SET_PRE_LOADING POWER_ON=DISABLE", "BOX_SET_PRE_LOADING POWER_ON=ENABLE"}[value]
		}
	case "autoRefill":
		if !d.cfg.Printer.Controls.NativeCFS || value > 1 {
			return false
		}
		// Confirm the versioned box object is ready before forwarding the setting.
		if _, err := d.backend.cfsInventory(ctx, d.cfg.Printer.Controls.CFSModel); err != nil {
			return false
		}
		script = fmt.Sprintf("_BOX_SET_RUNOUT_SWAP ENABLE=%d", value)
	case "nozzleTemp2", "bedTemp2", "boxTemp2":
		object, format := "extruder", "M104 S%d"
		switch key {
		case "bedTemp2":
			object, format = "heater_bed", "M140 S%d"
		case "boxTemp2":
			object, format = d.cfg.ChamberHeater, "SET_HEATER_TEMPERATURE HEATER=%s TARGET=%d"
			if object == "" {
				return false
			}
		}
		maximum, known := configuredHeaterLimits(ctx, d.backend)[object]
		if !known || value > maximum {
			return false
		}
		if key == "boxTemp2" {
			script = fmt.Sprintf(format, strings.TrimPrefix(object, "heater_generic "), value)
		} else {
			script = fmt.Sprintf(format, value)
		}
	case "setFeedratePct":
		if value == 0 || value > controls.MaxSpeedPercent {
			return false
		}
		script = fmt.Sprintf("M220 S%d", value)
	case "setFlowratePct":
		if value == 0 || value > controls.MaxFlowPercent {
			return false
		}
		script = fmt.Sprintf("M221 S%d", value)
	default:
		script = peripheralCommand(controls.PeripheralProfile, key, value)
	}
	return script != "" && d.backend.script(ctx, script) == nil
}

func peripheralCommand(profile, key string, value int) string {
	if profile == "" || value > 100 {
		return ""
	}
	if key == "led" {
		brightness := float64(value) / 100
		if value == 1 {
			brightness = 1 // The binary switch also sends 1 for full brightness.
		}
		pin := "LED"
		if profile == "native-k2" {
			pin = "chamber_led"
		}
		return fmt.Sprintf("SET_PIN PIN=%s VALUE=%.2f", pin, brightness)
	}
	if key == "fan" {
		key = "modelFanPct"
	}
	duty := int(float64(value) / 100 * 255)
	if profile == "stock-k2" {
		switch key {
		case "modelFanPct":
			return fmt.Sprintf("M106 P0 S%d F1", duty)
		case "caseFanPct":
			return fmt.Sprintf("M106 P1 S%d F1", duty)
		case "auxiliaryFanPct":
			return fmt.Sprintf("M106 P2 S%d F1", duty)
		}
	}
	if profile == "native-k2" {
		switch key {
		case "modelFanPct":
			return fmt.Sprintf("M106 S%d", duty)
		case "caseFanPct":
			return fmt.Sprintf("SET_TEMPERATURE_FAN_MANUAL_SPEED TEMPERATURE_FAN=chamber_exhaust_fans SPEED=%.2f", float64(value)/100)
		case "auxiliaryFanPct":
			return fmt.Sprintf("SET_FAN_SPEED FAN=auxiliary_fan SPEED=%.2f", float64(value)/100)
		}
	}
	return ""
}
