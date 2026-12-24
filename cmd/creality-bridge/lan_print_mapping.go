package main

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"
)

// A LAN client sends its assignments and start command on the same socket.
type lanPrintMatch struct {
	file        string
	assignments []printAssignment
}

func lanPrintFile(filename string) string {
	for _, root := range []string{gcodeRoot, "/usr/data/printer_data/gcodes/", "/local/"} {
		if file, ok := strings.CutPrefix(filename, root); ok &&
			relativeFile(file) && strings.EqualFold(path.Ext(file), ".gcode") {
			return file
		}
	}
	return ""
}

func decodeLANPrintMatch(raw json.RawMessage) (lanPrintMatch, bool) {
	var wire struct {
		Path string
		List []struct {
			ID         string
			BoxID      json.Number
			MaterialID json.Number
		}
	}
	if err := json.Unmarshal(raw, &wire); err != nil || len(wire.List) == 0 || len(wire.List) > 16 {
		return lanPrintMatch{}, false
	}
	file := lanPrintFile(wire.Path)
	if file == "" {
		return lanPrintMatch{}, false
	}
	match := lanPrintMatch{file: file}
	seen := make(map[string]bool, len(wire.List))
	for _, item := range wire.List {
		box, boxErr := item.BoxID.Int64()
		slot, slotErr := item.MaterialID.Int64()
		if !printToolID.MatchString(item.ID) || seen[item.ID] ||
			boxErr != nil || slotErr != nil || box < 0 || box > 4 ||
			slot < 0 || slot > 3 || (box == 0 && slot != 0) {
			return lanPrintMatch{}, false
		}
		destination := "R1A"
		if box != 0 {
			destination = fmt.Sprintf("T%d%c", box, 'A'+slot)
		}
		match.assignments = append(match.assignments, printAssignment{source: item.ID, slot: destination})
		seen[item.ID] = true
	}
	return match, true
}

func (m lanPrintMatch) startCalibration(raw json.RawMessage) (calibrate, ok bool) {
	var start struct {
		Gcode          string
		EnableSelfTest json.RawMessage
	}
	if m.file == "" || json.Unmarshal(raw, &start) != nil || lanPrintFile(start.Gcode) != m.file {
		return false, false
	}
	switch string(start.EnableSelfTest) {
	case "", "0":
		return false, true
	case "1":
		return true, true
	default:
		return false, false
	}
}
