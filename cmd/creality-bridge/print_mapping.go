package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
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
	var items []map[string]string
	if json.Unmarshal(raw, &items) != nil || items == nil || len(items) > 16 {
		return nil, false
	}
	var assignments []printAssignment
	for _, item := range items {
		a := printAssignment{item["filamentId"], item["cId"], item["filamentsColor"], item["filamentType"]}
		if !printToolID.MatchString(a.slot) && a.slot != "R1A" {
			return nil, false
		}
		switch {
		case len(item) == 2 && printToolID.MatchString(a.source):
		case (len(item) == 3 && a.source == "" || len(item) == 4 && printToolID.MatchString(a.source)) && printColor.MatchString(a.color) && printMaterial.MatchString(a.material) &&
			a.material == strings.TrimSpace(a.material):
		default:
			return nil, false
		}
		assignments = append(assignments, a)
	}
	return assignments, true
}

func (m *moonraker) startPrint(ctx context.Context, name string, assignments []printAssignment) error {
	if len(assignments) == 0 {
		body, _ := json.Marshal(map[string]string{"filename": name})
		return m.post(ctx, "/printer/print/start", string(body))
	}
	invalid := errors.New("native CFS print mapping unavailable or incomplete")
	if len(name) > 255 || !relativeFile(name) || !nativePrintName.MatchString(name) {
		return invalid
	}
	if err := m.script(ctx, fmt.Sprintf(`BOX_PRINT_INFO FILENAME="%s"`, name)); err != nil {
		return err
	}
	var status struct {
		Box struct {
			nativeCFS
			MappingVersion int `json:"print_mapping_version"`
			Info           struct {
				Filename string
				Tools    []struct {
					Tool            *int
					Color, Material string
				}
			} `json:"print_info"`
		}
	}
	if err := m.query(ctx, url.Values{"box": {nativeCFSFields + ",print_mapping_version,print_info"}}, &status); err != nil {
		return err
	}
	box := status.Box
	if box.MappingVersion != 1 || box.Info.Filename != name || len(box.Info.Tools) != len(assignments) {
		return invalid
	}
	if _, err := box.inventory(""); err != nil {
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
		index, ok := destinations[a.slot]
		if !ok {
			return invalid
		}
		tool := -1
		for _, candidate := range box.Info.Tools {
			if candidate.Tool == nil || *candidate.Tool < 0 || *candidate.Tool >= len(mapping) {
				return invalid
			}
			n := *candidate.Tool
			id := fmt.Sprintf("T%d%c", n/4+1, "ABCD"[n%4])
			match := id == a.source
			if a.source == "" {
				match = printColor.MatchString(candidate.Color) && strings.EqualFold(candidate.Color[len(candidate.Color)-6:], a.color[len(a.color)-6:]) &&
					candidate.Material == a.material
			}
			if match {
				if tool >= 0 {
					return invalid
				}
				tool = n
			}
		}
		if tool < 0 || mapping[tool] != "" {
			return invalid
		}
		mapping[tool] = fmt.Sprintf("%d:%d", tool, index)
	}
	pairs := make([]string, 0, len(assignments))
	for _, pair := range mapping {
		if pair != "" {
			pairs = append(pairs, pair)
		}
	}
	return m.script(ctx, fmt.Sprintf(`BOX_PRINT_START FILENAME="%s" MAP=%s`, name, strings.Join(pairs, ",")))
}
