package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func (d *rpcDispatcher) setting(ctx context.Context, key, raw string) bool {
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 || strconv.Itoa(value) != raw {
		return false
	}
	controls := d.cfg.Printer.Controls
	profile := selectedBackend(controls)
	var script string
	switch key {
	case "cAutoFeed", "cSelfTest":
		if !controls.NativeCFS || value > 1 {
			return false
		}
		if _, supported := d.backend.cfsSwitchSettings(ctx, controls)[key]; !supported {
			return false
		}
		if controls.PeripheralProfile != "stock-k2" {
			command := "_BOX_SET_RFID_STARTUP_READING"
			if key == "cAutoFeed" {
				command = "_BOX_SET_RFID_INSERT_READING"
			}
			script = fmt.Sprintf("%s ENABLE=%d", command, value)
		} else if key == "cAutoFeed" {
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
		object, format := profile.Heaters["nozzle"], profile.HeaterCommands["nozzle"]
		switch key {
		case "bedTemp2":
			object, format = profile.Heaters["bed"], profile.HeaterCommands["bed"]
		case "boxTemp2":
			object, format = d.cfg.ChamberHeater, profile.HeaterCommands["chamber"]
			if object == "" {
				return false
			}
		}
		limits := configuredBackendLimits(ctx, d.backend)
		limit := limits[object].MaxTemp
		maximum, known := int(limit), limit >= 1 && limit <= 1000
		if key == "boxTemp2" {
			maximum, known = chamberTargetLimit(limits, object)
		}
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
		script = fmt.Sprintf(profile.SpeedCommand, value)
	case "setFlowratePct":
		if value == 0 || value > controls.MaxFlowPercent {
			return false
		}
		script = fmt.Sprintf(profile.FlowCommand, value)
	default:
		script = profile.peripheralCommand(key, value)
	}
	if script == "" || d.backend.script(ctx, script) != nil {
		return false
	}
	d.requestFanReadback(fanStatusKey(key))
	d.requestStatusReadback()
	return true
}

func (d *rpcDispatcher) requestStatusReadback() {
	select {
	case d.statusRefresh <- struct{}{}:
	default:
	}
}

func peripheralCommand(profile, key string, value int) string {
	return selectedBackend(registration.ControlConfig{PeripheralProfile: profile}).peripheralCommand(key, value)
}
