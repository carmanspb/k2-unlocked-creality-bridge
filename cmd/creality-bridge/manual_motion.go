package main

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
)

var cloudAxisMove = regexp.MustCompile(`^G[01] ([XYZ])(-?(?:0|[1-9][0-9]{0,3})(?:\.[0-9]{1,3})?)$`)

// Match a single motion command and leave its arguments for Klipper to validate.
var nativeCloudMotion = regexp.MustCompile(`(?i)^[ \t]*(?:G28|G[01])(?:[ \tA-Z][\t -~]*)?$`)

func (d *rpcDispatcher) manualMotion(ctx context.Context, raw json.RawMessage) bool {
	var input string
	if json.Unmarshal(raw, &input) != nil {
		return false
	}
	if d.cfg.Printer.BackendProfile == "k2-unlocked" {
		return nativeCloudMotion.MatchString(input) && d.actionResult(d.backend.script(ctx, input))
	}
	if d.cfg.Printer.Controls.PeripheralProfile != "stock-k2" {
		return false
	}
	match := cloudAxisMove.FindStringSubmatch(input)
	switch input {
	case "G28", "G28 X Y", "G28 Z":
	default:
		if match == nil {
			return false
		}
	}
	var status struct {
		readiness
		ConfigFile struct {
			Settings struct {
				Motion struct {
					Enabled bool
				} `json:"cloud_manual_motion"`
			}
		} `json:"configfile"`
	}
	if err := d.backend.query(ctx, url.Values{"webhooks": {"state"}, "configfile": {"settings"}}, &status); err != nil ||
		status.Webhooks.State != "ready" || !status.ConfigFile.Settings.Motion.Enabled {
		return false
	}
	if match == nil {
		return d.actionResult(d.backend.script(ctx, input))
	}
	position, err := strconv.ParseFloat(match[2], 64)
	if err != nil {
		return false
	}
	return d.actionResult(d.backend.script(ctx, "G0 "+match[1]+strconv.FormatFloat(position, 'f', -1, 64)))
}
