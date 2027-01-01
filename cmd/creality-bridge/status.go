package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"time"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

const bridgeVersion = "0.0.1"
const printerStatusInterval = 4 * time.Second

func declaration(cfg registration.Config) map[string]any {
	formatted := cfg.Printer.FormattedMAC()
	address := cfg.Printer.IP
	if cfg.Printer.MediaBaseURL != "" {
		if media, err := url.Parse(cfg.Printer.MediaBaseURL); err == nil {
			address = media.Host
		}
	}
	serial := cfg.Printer.CloudSerial()
	return map[string]any{
		"sn": serial, "deviceSn": serial, "productionSn": serial, "factorySn": serial,
		"mac": formatted, "macAddress": formatted, "model": cfg.ModelCode(), "hostname": "K2 Unlocked bridge",
		"netIP": address, "printerVersion": cfg.Printer.FirmwareVersion, "modelVersion": cfg.Printer.FirmwareVersion,
		"tag": bridgeVersion, "enableAITest": 0, "enableFaultStop": 0, "firstFaultReminder": 0,
		"darkUpgrade": 0, "support3mf": 0, "features": "[]", "camera": 0, "video": 0, "livestream": 0,
		"machine_ptc_exist": 0, "maxBoxTemp": 0,
	}
}

type backendLimits struct {
	Chamber          string
	MaxTemp          float64  `json:"max_temp"`
	MaxChamberTarget *float64 `json:"max_chamber_target"`
	MaxSpeedPercent  int      `json:"variable_max_speed_percent"`
	MaxFlowPercent   int      `json:"variable_max_flow_percent"`
}

func configuredBackendLimits(ctx context.Context, backend *moonraker) map[string]backendLimits {
	var status struct {
		readiness
		ConfigFile struct {
			Settings map[string]backendLimits
		} `json:"configfile"`
	}
	if err := backend.query(ctx, url.Values{"webhooks": {"state"}, "configfile": {"settings"}}, &status); err != nil ||
		status.Webhooks.State != "ready" {
		return nil
	}
	return status.ConfigFile.Settings
}

var chamberHeaterName = regexp.MustCompile(`^heater_generic [A-Za-z0-9_-]+$`)

func configuredChamber(limits map[string]backendLimits, fallback string) string {
	name := limits["ptc_power_limiter"].Chamber
	if name == "" {
		name = fallback
	}
	if value := limits[name].MaxTemp; chamberHeaterName.MatchString(name) && value >= 1 && value <= 1000 {
		return name
	}
	return ""
}

// Use the printer's operating limit when specified. The heater's max_temp
// can be a shutdown threshold above the usable target range.
func chamberTargetLimit(limits map[string]backendLimits, heater string) (int, bool) {
	maximum := limits[heater].MaxTemp
	if !chamberHeaterName.MatchString(heater) || maximum < 1 || maximum > 1000 {
		return 0, false
	}
	if target := limits["k2_print_warmup"].MaxChamberTarget; target != nil {
		maximum = min(maximum, *target)
	}
	if maximum < 0 {
		return 0, false
	}
	return int(maximum), true
}

func (limits backendLimits) overrideLimits() (speed, flow int) {
	if limits.MaxSpeedPercent > 0 && limits.MaxSpeedPercent <= 1<<31-1 {
		speed = limits.MaxSpeedPercent
	}
	if limits.MaxFlowPercent > 0 && limits.MaxFlowPercent <= 1<<31-1 {
		flow = limits.MaxFlowPercent
	}
	return speed, flow
}

type heaterReading struct {
	Temperature *float64
	Target      *float64
}

var jobStates = map[string]int{"standby": 0, "printing": 1, "complete": 2, "error": 3, "cancelled": 4, "paused": 5}

func snapshot(ctx context.Context, backend *moonraker, chamber string, controls registration.ControlConfig) (map[string]any, map[string]int, error) {
	profile := selectedBackend(controls)
	objects := url.Values{
		"webhooks": {"state"}, "print_stats": {"state,filename,print_duration,info"},
		"virtual_sdcard": {"progress"}, profile.Heaters["nozzle"]: {"temperature,target"}, profile.Heaters["bed"]: {"temperature,target"},
	}
	if chamber != "" {
		objects.Set(chamber, "temperature,target")
	}
	pins := profile.queryPeripherals(objects)
	readMovement := controls.PeripheralProfile != "" || controls.MaxSpeedPercent > 0 || controls.MaxFlowPercent > 0
	if readMovement {
		objects.Set("gcode_move", "speed_factor,gcode_position,extrude_factor")
		objects.Set("toolhead", "homed_axes")
	}
	if controls.NativeCFS || controls.BackendProfile != "" {
		switch {
		case controls.BackendProfile == "stock-k2":
			objects.Set("box", stockCFSFields)
		default:
			fields := nativeCFSFields + ",operation,filament_detected"
			if controls.PeripheralProfile == "stock-k2" {
				fields += ",cloud_cfs_settings"
			} else {
				fields += "," + nativeRFIDFields
			}
			objects.Set("box", fields)
		}
	}
	var status struct {
		readiness
		PrintStats struct {
			State    string
			Filename *string
			Duration *float64 `json:"print_duration"`
			Info     struct {
				Layer *int `json:"current_layer"`
				Total *int `json:"total_layer"`
			}
		} `json:"print_stats"`
		VirtualSD struct{ Progress *float64 } `json:"virtual_sdcard"`
		Extruder  heaterReading
		Bed       heaterReading `json:"heater_bed"`
	}
	var raw json.RawMessage
	if err := backend.query(ctx, objects, &raw); err != nil {
		return nil, nil, err
	}
	// Decode the dynamic chamber object with the same validation as the fixed heaters.
	if err := json.Unmarshal(raw, &status); err != nil {
		return nil, nil, errors.New("invalid Moonraker status")
	}
	switch status.Webhooks.State {
	case "ready":
	case "startup", "shutdown", "error":
		return nil, nil, errMoonrakerUnavailable
	default:
		return nil, nil, errors.New("invalid Moonraker availability state")
	}
	job := status.PrintStats
	state, valid := jobStates[job.State]
	if !valid || job.Filename == nil || job.Duration == nil || *job.Duration < 0 || *job.Duration >= 1<<31 ||
		status.VirtualSD.Progress == nil || *status.VirtualSD.Progress < 0 || *status.VirtualSD.Progress > 1 {
		return nil, nil, errors.New("invalid Moonraker job status")
	}
	filename := *job.Filename
	if (filename != "" && !relativeFile(filename)) || ((state == 1 || state == 2 || state == 5) && filename == "") {
		return nil, nil, errors.New("invalid Moonraker job filename")
	}
	if job.Info.Layer != nil && (*job.Info.Layer < 0 || *job.Info.Layer > 1<<31-1) {
		return nil, nil, errors.New("invalid Moonraker layer status")
	}
	progress := int(*status.VirtualSD.Progress * 100)
	switch state {
	case 0, 3, 4:
		progress = 0
	case 2:
		progress = 100
	}
	attributes := map[string]any{"connect": 1, "state": state, "print": filename}
	telemetry := map[string]int{"printProgress": progress, "printJobTime": int(*job.Duration)}
	if job.Info.Layer != nil {
		attributes["layer"] = *job.Info.Layer
	}
	if backend.lan.Load() != nil {
		if fraction := *status.VirtualSD.Progress; (state == 1 || state == 5) && fraction > 0 {
			telemetry["_lanRemaining"] = int(min(*job.Duration*(1/fraction-1), float64(1<<31-1)))
		}
		if job.Info.Total != nil && *job.Info.Total > 0 && *job.Info.Total <= 1<<31-1 {
			telemetry["_lanTotalLayer"] = *job.Info.Total
		}
	}
	if controls.BackendProfile == "k2-unlocked" {
		// Workbench uses this flag for active jobs without a Cloud print ID.
		active := 0
		if job.State == "printing" || job.State == "paused" {
			active = 1
		}
		attributes["mcu_is_print"] = active
		telemetry["mcu_is_print"] = active
		telemetry["printLeftTime"] = 0
		if fraction := *status.VirtualSD.Progress; active == 1 && fraction > 0 && *job.Duration > 0 {
			// Project remaining seconds from Moonraker's fractional file progress.
			telemetry["printLeftTime"] = int(min(*job.Duration*(1/fraction-1), float64(1<<31-1)))
		}
		if job.Info.Total != nil && *job.Info.Total > 0 && *job.Info.Total <= 1<<31-1 {
			attributes["TotalLayer"] = *job.Info.Total
		}
	}
	var extras map[string]json.RawMessage
	if (chamber != "" || readMovement || controls.NativeCFS || controls.BackendProfile != "") && json.Unmarshal(raw, &extras) != nil {
		return nil, nil, errors.New("invalid Moonraker peripheral status")
	}
	if controls.BackendProfile != "" {
		if !profile.matches(extras) {
			return nil, nil, errBackendProfileMismatch
		}
		if json.Unmarshal(extras[profile.Heaters["nozzle"]], &status.Extruder) != nil ||
			json.Unmarshal(extras[profile.Heaters["bed"]], &status.Bed) != nil {
			return nil, nil, errors.New("invalid Moonraker nozzle or bed status")
		}
	}
	if err := addHeater(attributes, telemetry, "nozzleTemp", status.Extruder); err != nil {
		return nil, nil, err
	}
	if err := addHeater(attributes, telemetry, "bedTemp", status.Bed); err != nil {
		return nil, nil, err
	}
	if chamber != "" {
		var reading heaterReading
		if json.Unmarshal(extras[chamber], &reading) != nil {
			return nil, nil, errors.New("invalid Moonraker chamber status")
		}
		if err := addHeater(attributes, telemetry, "boxTemp", reading); err != nil {
			return nil, nil, err
		}
	}
	reportPeripherals(extras, pins, attributes, telemetry)
	if controls.PeripheralProfile == "stock-k2" {
		if settings, err := backend.readPreparationOptions(ctx); err == nil {
			var image string
			if json.Unmarshal(settings["printFileImg"], &image) == nil && relativeFile(image) {
				attributes["printFileImg"] = image
			}
			for _, key := range []string{"enableSelfTest", "autoLeveling", "chatteringOpt"} {
				if value := string(settings[key]); value == "0" || value == "1" {
					attributes[key] = int(value[0] - '0')
				}
			}
			if name, ok := localFile(settings["opGcodeFile"], "printbox:"); ok {
				attributes["opGcodeFile"] = "printbox:/local/" + name
				var id string
				if json.Unmarshal(settings["printId"], &id) == nil && safeUploadText(id, 255) {
					attributes["printId"] = id
				}
			}
		}
	}
	if controls.NativeCFS {
		var box struct {
			nativeCFS
			Operation        json.RawMessage
			Settings         json.RawMessage `json:"cloud_cfs_settings"`
			FilamentDetected *bool           `json:"filament_detected"`
		}
		if json.Unmarshal(extras["box"], &box) == nil {
			if box.FilamentDetected != nil {
				// Creality's detector flag is active low.
				attributes["materialDetector1"] = 1
				if *box.FilamentDetected {
					attributes["materialDetector1"] = 0
				}
			}
			if inventory, err := box.inventory(controls.CFSModel, status.PrintStats.State == "printing" || status.PrintStats.State == "paused"); err == nil {
				attributes["feedState"] = 0
				if box.Operation != nil {
					var operation struct {
						Kind, State           string
						Progress, Temperature *int
					}
					if json.Unmarshal(box.Operation, &operation) == nil {
						feed := 0
						if operation.State == "running" {
							switch operation.Kind {
							case "load", "change":
								feed = 1
							case "unload":
								feed = 11
							}
						}
						attributes["feedState"] = feed
						if operation.Kind == "load" || operation.Kind == "change" || operation.Kind == "unload" {
							if operation.Progress != nil && *operation.Progress >= 0 && *operation.Progress <= 100 {
								attributes["feedStateProgress"] = *operation.Progress
							}
							if operation.Temperature != nil && *operation.Temperature >= 0 && *operation.Temperature <= 1000 {
								attributes["feedStateTemp2"] = *operation.Temperature
							}
						}
					}
				}
				boxes := inventory["cfsList"].([]map[string]any)
				present := 0
				if len(boxes) != 0 {
					present = 1
				}
				attributes["cfsConnect"], attributes["cfsInsert"], attributes["multicolor"] = present, present, 1
				attributes["boxsInfo"] = box.legacyBoxes(boxes)
				for key, value := range inventory {
					attributes[key] = value
				}
				if controls.PeripheralProfile == "stock-k2" {
					var settings map[string]int
					if json.Unmarshal(box.Settings, &settings) == nil {
						for key, value := range validCFSPreloadSettings(settings) {
							attributes[key] = value
						}
					}
				} else {
					var settings cfsRFIDSettings
					if json.Unmarshal(extras["box"], &settings) == nil {
						for key, value := range settings.cloudSettings() {
							attributes[key] = value
						}
					}
				}
			}
		}
	}
	if controls.BackendProfile == "stock-k2" {
		if inventory, boxes := stockCFSInventory(extras["box"]); inventory != nil {
			publishLegacyCFS(attributes, inventory, boxes)
		}
	}

	return attributes, telemetry, nil
}

func publishLegacyCFS(attributes, inventory, boxes map[string]any) {
	present := 0
	if len(inventory["cfsList"].([]map[string]any)) != 0 {
		present = 1
	}
	attributes["cfsConnect"], attributes["cfsInsert"], attributes["multicolor"] = present, present, 1
	attributes["boxsInfo"] = boxes
	for key, value := range inventory {
		attributes[key] = value
	}
}

func addHeater(attrs map[string]any, values map[string]int, name string, reading heaterReading) error {
	if reading.Temperature == nil || reading.Target == nil ||
		*reading.Temperature <= -(1<<31) || *reading.Temperature >= 1<<31 ||
		*reading.Target < 0 || *reading.Target >= 1<<31 {
		return errors.New("invalid Moonraker heater status")
	}
	values[name] = int(*reading.Temperature)
	attrs[name+"2"] = int(*reading.Target)
	return nil
}
