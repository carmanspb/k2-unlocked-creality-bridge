package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var (
	nativePrintName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./ -]*\.gcode$`)
	printToolID     = regexp.MustCompile(`^T[1-4][A-D]$`)
	printColor      = regexp.MustCompile(`^#[0-9A-Fa-f]{6,8}$`)
	printMaterial   = regexp.MustCompile(`^[A-Za-z0-9 _+./:-]{1,64}$`)
)

type printAssignment struct{ source, slot, color, material string }

func decodePrintAssignments(raw json.RawMessage) ([]printAssignment, bool) {
	if raw == nil {
		return nil, true
	}
	var items []map[string]*string
	if json.Unmarshal(raw, &items) != nil || items == nil || len(items) > 16 {
		return nil, false
	}
	var assignments []printAssignment
	seen := make(map[string]bool)
	for _, item := range items {
		if (len(item) == 2) != (len(items[0]) == 2) {
			return nil, false
		}
		var a printAssignment
		for key, value := range item {
			if value == nil {
				return nil, false
			}
			switch key {
			case "filamentId":
				a.source = *value
			case "cId":
				a.slot = *value
			case "filamentsColor":
				a.color = *value
			case "filamentType":
				a.material = *value
			default:
				return nil, false
			}
		}
		if number, err := strconv.Atoi(a.source); err == nil && number >= 1 && number <= 16 && strconv.Itoa(number) == a.source {
			a.source = printSourceID(number - 1)
		}
		if !printToolID.MatchString(a.slot) && a.slot != "R1A" {
			return nil, false
		}
		switch {
		case len(item) == 2 && printToolID.MatchString(a.source) && !seen[a.source]:
			seen[a.source] = true
		case (len(item) == 3 && a.source == "" || len(item) == 4 && (a.source == "" || printToolID.MatchString(a.source))) && printColor.MatchString(a.color) && printMaterial.MatchString(a.material) &&
			a.material == strings.TrimSpace(a.material):
		default:
			return nil, false
		}
		assignments = append(assignments, a)
	}
	return assignments, true
}

type nativePrintTool struct {
	Tool            *int
	Color, Material string
	UsedMM          *float64 `json:"used_mm"`
}

type nativePrintStatus struct {
	nativeCFS
	MappingVersion int `json:"print_mapping_version"`
	Info           struct {
		Filename string
		Tools    []nativePrintTool
	} `json:"print_info"`
}

var errPrintMapping = errors.New("native CFS print mapping unavailable or incomplete")

func (m *moonraker) inspectPrint(ctx context.Context, name string) (nativePrintStatus, error) {
	var status struct{ Box nativePrintStatus }
	if len(name) > 255 || !relativeFile(name) || !nativePrintName.MatchString(name) {
		return status.Box, errPrintMapping
	}
	if err := m.script(ctx, fmt.Sprintf(`BOX_PRINT_INFO FILENAME="%s"`, name)); err != nil {
		return status.Box, err
	}
	if err := m.query(ctx, url.Values{"box": {nativeCFSFields + ",print_mapping_version,print_info"}}, &status); err != nil {
		return status.Box, err
	}
	box := status.Box
	if box.MappingVersion != 1 || box.Info.Filename != name || len(box.Info.Tools) > 16 {
		return box, errPrintMapping
	}
	var seen [16]bool
	for _, tool := range box.Info.Tools {
		if tool.Tool == nil || *tool.Tool < 0 || *tool.Tool >= len(seen) || seen[*tool.Tool] {
			return box, errPrintMapping
		}
		seen[*tool.Tool] = true
	}
	return box, nil
}

func printSourceID(tool int) string {
	return fmt.Sprintf("T%d%c", tool/4+1, "ABCD"[tool%4])
}

func (m *moonraker) startPrint(ctx context.Context, name string, assignments []printAssignment, calibrate bool) error {
	if len(assignments) == 0 {
		return m.startUnmappedPrint(ctx, name, calibrate)
	}
	return m.startMappedPrint(ctx, name, assignments, false, calibrate)
}

func (m *moonraker) startUnmappedPrint(ctx context.Context, name string, calibrate bool) error {
	if calibrate {
		if err := m.requirePrintCalibration(ctx); err != nil {
			return err
		}
		// LAN and Cloud local filenames have already passed relativeFile, including its control-character checks.
		filename := strings.ReplaceAll(name, `"`, `\"`)
		return m.script(ctx, fmt.Sprintf(`SDCARD_PRINT_FILE FILENAME="%s" CALIBRATE=1`, filename))
	}
	body, _ := json.Marshal(map[string]string{"filename": name})
	return m.post(ctx, "/printer/print/start", string(body))
}

func (m *moonraker) requirePrintCalibration(ctx context.Context) error {
	var status struct {
		SD struct{ Calibrate *bool } `json:"virtual_sdcard"`
	}
	if err := m.query(ctx, url.Values{"virtual_sdcard": {"calibrate"}}, &status); err != nil {
		return err
	}
	if status.SD.Calibrate == nil {
		return errors.New("pre-print calibration is unavailable")
	}
	return nil
}

func (m *moonraker) startMappedPrint(ctx context.Context, name string, assignments []printAssignment, allowUnusedTools, calibrate bool) error {
	if calibrate {
		if err := m.requirePrintCalibration(ctx); err != nil {
			return err
		}
	}
	box, err := m.inspectPrint(ctx, name)
	if err != nil {
		return err
	}
	if _, err := box.inventory("", false); err != nil {
		return err
	}
	destinations := make(map[string]int)
	for _, unit := range box.Boxes {
		if unit.Online {
			for i, index := range unit.Slots {
				destinations[fmt.Sprintf("T%d%c", unit.Address, "ABCD"[i])] = index
			}
		}
	}
	for _, slot := range box.Slots {
		if slot.External && slot.Index != nil {
			destinations["R1A"] = *slot.Index
		}
	}
	var mapping [16]string
	for _, a := range assignments {
		tool := -1
		for _, candidate := range box.Info.Tools {
			n := *candidate.Tool
			id := printSourceID(n)
			match := id == a.source
			if a.source == "" {
				match = printColor.MatchString(candidate.Color) && strings.EqualFold(candidate.Color[len(candidate.Color)-6:], a.color[len(a.color)-6:]) &&
					candidate.Material == a.material
			}
			if match {
				if tool >= 0 {
					return errPrintMapping
				}
				tool = n
			}
		}
		if tool < 0 && allowUnusedTools && a.source != "" {
			// LAN slicers can send assignments for every configured project filament.
			continue
		}
		if tool < 0 || mapping[tool] != "" {
			return errPrintMapping
		}
		index, ok := destinations[a.slot]
		if !ok {
			return errPrintMapping
		}
		mapping[tool] = fmt.Sprintf("%d:%d", tool, index)
	}
	pairs := make([]string, 0, len(assignments))
	for _, pair := range mapping {
		if pair != "" {
			pairs = append(pairs, pair)
		}
	}
	if len(pairs) == 0 || len(pairs) != len(box.Info.Tools) {
		return errPrintMapping
	}
	command := fmt.Sprintf(`BOX_PRINT_START FILENAME="%s" MAP=%s`, name, strings.Join(pairs, ","))
	if calibrate {
		command += " CALIBRATE=1"
	}
	return m.script(ctx, command)
}
