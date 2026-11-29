package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"path"
	"strings"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

const bridgeVersion = "0.0.1"

func declaration(cfg registration.Config) map[string]any {
	mac := strings.ToUpper(cfg.Printer.MAC)
	serial := "K2U-" + mac
	formatted := strings.Join([]string{mac[:2], mac[2:4], mac[4:6], mac[6:8], mac[8:10], mac[10:]}, ":")
	return map[string]any{
		"sn": serial, "deviceSn": serial, "productionSn": serial, "factorySn": serial,
		"mac": formatted, "macAddress": formatted, "model": cfg.ModelCode(), "hostname": "K2 Unlocked bridge",
		"netIP": cfg.Printer.IP, "printerVersion": cfg.Printer.FirmwareVersion, "modelVersion": cfg.Printer.FirmwareVersion,
		"tag": bridgeVersion, "enableAITest": 0, "enableFaultStop": 0, "firstFaultReminder": 0,
		"darkUpgrade": 0, "support3mf": 0, "features": "[]", "camera": 0, "video": 0, "livestream": 0,
	}
}

func heaterLimits(ctx context.Context, backend *moonraker) map[string]any {
	var status struct {
		readiness
		ConfigFile struct {
			Settings map[string]struct {
				MaxTemp float64 `json:"max_temp"`
			}
		} `json:"configfile"`
	}
	if err := backend.query(ctx, url.Values{"webhooks": {"state"}, "configfile": {"settings"}}, &status); err != nil ||
		status.Webhooks.State != "ready" {
		return nil
	}
	limits := make(map[string]any, 2)
	for setting, name := range map[string]string{"extruder": "maxNozzleTemp", "heater_bed": "maxBedTemp"} {
		if value := status.ConfigFile.Settings[setting].MaxTemp; value > 0 && value <= 1000 {
			limits[name] = int(value)
		}
	}
	return limits
}

type heaterReading struct {
	Temperature *float64
	Target      *float64
}

var jobStates = map[string]int{"standby": 0, "printing": 1, "complete": 2, "error": 3, "cancelled": 4, "paused": 5}

func snapshot(ctx context.Context, backend *moonraker, chamber string) (map[string]any, map[string]int, error) {
	objects := url.Values{
		"webhooks": {"state"}, "print_stats": {"state,filename,print_duration,info"},
		"virtual_sdcard": {"progress"}, "extruder": {"temperature,target"}, "heater_bed": {"temperature,target"},
	}
	if chamber != "" {
		objects.Set(chamber, "temperature,target")
	}
	var status struct {
		readiness
		PrintStats struct {
			State, Filename string
			Duration        *float64 `json:"print_duration"`
			Info            struct {
				Layer *int `json:"current_layer"`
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
	if status.Webhooks.State != "ready" {
		return nil, nil, errors.New("Moonraker is not ready")
	}
	job := status.PrintStats
	state, valid := jobStates[job.State]
	filename := job.Filename
	if !valid || job.Duration == nil || *job.Duration < 0 || *job.Duration >= 1<<31 ||
		status.VirtualSD.Progress == nil || *status.VirtualSD.Progress < 0 || *status.VirtualSD.Progress > 1 ||
		(filename != "" && (path.IsAbs(filename) || path.Clean(filename) != filename ||
			filename == ".." || strings.HasPrefix(filename, "../") || strings.ContainsAny(filename, "\\\r\n\x00"))) ||
		((state == 1 || state == 2 || state == 5) && filename == "") {
		return nil, nil, errors.New("invalid Moonraker job status")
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
	if job.Info.Layer != nil && *job.Info.Layer >= 0 && *job.Info.Layer <= 1<<31-1 {
		attributes["layer"] = *job.Info.Layer
	}
	if err := addHeater(attributes, telemetry, "nozzleTemp", status.Extruder); err != nil {
		return nil, nil, err
	}
	if err := addHeater(attributes, telemetry, "bedTemp", status.Bed); err != nil {
		return nil, nil, err
	}
	if chamber != "" {
		var reading heaterReading
		var heaters map[string]json.RawMessage
		if json.Unmarshal(raw, &heaters) != nil || json.Unmarshal(heaters[chamber], &reading) != nil {
			return nil, nil, errors.New("invalid Moonraker chamber status")
		}
		if err := addHeater(attributes, telemetry, "boxTemp", reading); err != nil {
			return nil, nil, err
		}
	}
	return attributes, telemetry, nil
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
