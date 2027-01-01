package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

const nativeCFSFields = "api_version,api_revision,data_ready,driver_ready,boxes,slots,loaded_slot,runout_swap_enabled,runout"

type nativeCFS struct {
	Version     int   `json:"api_version"`
	Revision    int   `json:"api_revision"`
	DataReady   bool  `json:"data_ready"`
	DriverReady bool  `json:"driver_ready"`
	Refill      *bool `json:"runout_swap_enabled"`
	LoadedSlot  *int  `json:"loaded_slot"`
	Boxes       []nativeCFSBox
	Slots       []nativeCFSSlot
	Runout      *nativeCFSRunout
}

type nativeCFSRunout struct {
	LoadedSlot *int `json:"loaded_slot"`
	Chain      []int
}

type nativeCFSBox struct {
	Address       int
	Online        bool
	Slots         []int
	Humidity      *float64 `json:"humidity_pct"`
	Temperature   *float64 `json:"temp_c"`
	Compatibility *struct {
		Type              string
		Serial            string `json:"sn"`
		DrierState        int
		AC                int
		MaterialBinStatus []map[string]int
	} `json:"cloud_compatibility"`
}

type nativeCFSSlot struct {
	Index             *int
	Present           *bool
	External          bool
	Brand, Name       string
	Material          string
	Color             string
	TargetTemperature *int     `json:"target_temp"`
	RFIDPercent       *float64 `json:"rfid_percent"`
	RFIDReading       *bool    `json:"rfid_reading"`
	RFIDRefreshActive *bool    `json:"rfid_refresh_active"`
	Compatibility     *struct {
		RFID                                string
		RFIDState, EditStatus, State, Scrap int
		Progress                            *float64
		Attach                              *bool
	} `json:"cloud_compatibility"`
}

func (m *moonraker) cfsInventory(ctx context.Context, model string) (map[string]any, error) {
	var status struct {
		Box        nativeCFS
		PrintStats struct{ State string } `json:"print_stats"`
	}
	if err := m.query(ctx, url.Values{"box": {nativeCFSFields}, "print_stats": {"state"}}, &status); err != nil {
		return nil, err
	}
	return status.Box.inventory(model, status.PrintStats.State == "printing" || status.PrintStats.State == "paused")
}

func (c nativeCFS) inventory(model string, printActive bool) (map[string]any, error) {
	invalid := errors.New("native CFS status is unavailable or incompatible")
	if c.Version != 1 || c.Revision < 6 || !c.DataReady || !c.DriverReady || c.Refill == nil ||
		len(c.Boxes) > 4 || len(c.Slots) > 17 {
		return nil, invalid
	}
	slots := make(map[int]nativeCFSSlot, len(c.Slots))
	rack := map[string]any{}
	for _, slot := range c.Slots {
		if slot.Index == nil || *slot.Index < 0 || *slot.Index > 16 {
			return nil, invalid
		}
		index := *slot.Index
		if _, duplicate := slots[index]; duplicate {
			return nil, invalid
		}
		slots[index] = slot
		if slot.External {
			if len(rack) != 0 {
				return nil, invalid
			}
			rack = c.port("R1A", slot)
			// The native rack present flag describes the holder, not a filament sensor.
			if slot.Compatibility == nil || slot.Compatibility.Attach == nil {
				if c.LoadedSlot != nil && *c.LoadedSlot == index {
					rack["attach"] = true
				} else {
					delete(rack, "attach")
				}
			}
		}
	}
	var boxesByAddress [4]map[string]any
	var addresses [4]bool
	for _, box := range c.Boxes {
		if box.Address < 1 || box.Address > 4 || addresses[box.Address-1] || len(box.Slots) != 4 {
			return nil, invalid
		}
		addresses[box.Address-1] = true
		if !box.Online {
			continue
		}
		ports := make([]map[string]any, 0, 4)
		for position, index := range box.Slots {
			slot, found := slots[index]
			if !found || slot.External || index != (box.Address-1)*4+position {
				return nil, invalid
			}
			ports = append(ports, c.port(fmt.Sprintf("T%d%c", box.Address, 'A'+position), slot))
		}
		entry := map[string]any{"portList": ports}
		if box.Humidity != nil && *box.Humidity >= 0 && *box.Humidity <= 100 {
			entry["humidity"] = int(*box.Humidity)
		}
		if box.Temperature != nil && *box.Temperature >= -100 && *box.Temperature <= 150 {
			entry["cfsTemp"] = cfsWireDecimal(*box.Temperature)
		}
		if compat := box.Compatibility; compat != nil {
			entry["type"], entry["sn"], entry["drierState"], entry["ac"] = compat.Type, compat.Serial, compat.DrierState, compat.AC
			if len(compat.MaterialBinStatus) <= 16 {
				entry["materialBinStatus"] = compat.MaterialBinStatus
			}
			if model == "" {
				model = compat.Type
			}
		}
		if model != "" {
			entry["type"] = model
		}
		boxesByAddress[box.Address-1] = entry
	}
	boxes := make([]map[string]any, 0, len(c.Boxes))
	for _, box := range boxesByAddress {
		if box != nil {
			boxes = append(boxes, box)
		}
	}
	refill := 0
	if *c.Refill {
		refill = 1
	}
	// Determine refill eligibility from the measured levels before formatting them.
	var runout *nativeCFSRunout
	if printActive {
		runout = c.Runout
	}
	groups := refillGroups(boxes, runout)
	for _, box := range boxes {
		for _, port := range box["portList"].([]map[string]any) {
			formatFilamentProgress(port)
		}
	}
	formatFilamentProgress(rack)
	result := map[string]any{"cfsList": boxes, "rackFilament": rack, "autoRefill": refill, "same_material": groups}
	if model != "" {
		result["cfsName"] = model
	}
	return result, nil
}

func formatFilamentProgress(port map[string]any) {
	if level, ok := port["filamentProgress"].(float64); ok {
		port["filamentProgress"] = cfsWireDecimal(level)
	}
}

func cfsWireDecimal(value float64) float64 {
	rounded, _ := strconv.ParseFloat(strconv.FormatFloat(value, 'f', 2, 64), 64)
	return rounded
}

func refillGroups(boxes []map[string]any, runout *nativeCFSRunout) [][]any {
	type materialKey struct{ material, color string }
	slots := make(map[materialKey][]string)
	var order []materialKey
	physicalPorts := make(map[int]map[string]any)
	for _, box := range boxes {
		for _, port := range box["portList"].([]map[string]any) {
			id := port["cId"].(string)
			index := int(id[1]-'1')*4 + int(id[2]-'A')
			physicalPorts[index] = port
			material, _ := port["filamentType"].(string)
			color, _ := port["filamentsColor"].(string)
			level, _ := port["filamentProgress"].(float64)
			if port["attach"] != true || material == "" || color == "" || level <= 0 {
				continue
			}
			key := materialKey{material, color}
			if slots[key] == nil {
				order = append(order, key)
			}
			slots[key] = append(slots[key], port["cId"].(string))
		}
	}
	// The outgoing inlet can already be empty or refilled. Only Klipper
	// knows the material still in the print path and its replacement order.
	// The existing positional wire row has no independent source profile,
	// so derive its material/color from validated, live candidate slots.
	if runout != nil && runout.LoadedSlot != nil && len(runout.Chain) > 0 {
		source := physicalPorts[*runout.LoadedSlot]
		if source != nil {
			seen := map[int]bool{*runout.LoadedSlot: true}
			chain := []string{source["cId"].(string)}
			var key materialKey
			valid := true
			for _, index := range runout.Chain {
				candidate := physicalPorts[index]
				material, _ := candidate["filamentType"].(string)
				color, _ := candidate["filamentsColor"].(string)
				candidateKey := materialKey{material, color}
				if seen[index] || candidate["attach"] != true || material == "" || color == "" || (len(chain) > 1 && candidateKey != key) {
					valid = false
					break
				}
				seen[index] = true
				key = candidateKey
				chain = append(chain, candidate["cId"].(string))
			}
			if valid {
				if slots[key] == nil {
					order = append(order, key)
				}
				slots[key] = chain
			}
		}
	}
	groups := make([][]any, 0, len(order))
	for _, key := range order {
		if len(slots[key]) > 1 {
			groups = append(groups, []any{key.material, key.color, slots[key], key.material})
		}
	}
	return groups
}

// legacyBoxes provides the material-box attributes consumed by the Cloud app.
func (c nativeCFS) legacyBoxes(boxes []map[string]any) map[string]any {
	materialBoxes := make([]map[string]any, 0, len(boxes))
	for _, box := range boxes {
		ports := box["portList"].([]map[string]any)
		address := int(ports[0]["cId"].(string)[1] - '0')
		materials := make([]map[string]any, 0, len(ports))
		for index, port := range ports {
			item := map[string]any{"id": index, "rfid": ""}
			if material, ok := port["filamentType"]; ok {
				item["type"] = material
			}
			if color, ok := port["filamentsColor"].(string); ok {
				item["color"] = "#0" + color[3:]
			}
			if level, ok := port["filamentProgress"].(float64); ok {
				item["percent"] = int(math.Round(level * 100))
			}
			if selected, ok := port["selected"].(bool); ok {
				item["selected"] = 0
				if selected {
					item["selected"] = 1
				}
			}
			if attached, ok := port["attach"].(bool); ok {
				item["state"], item["editStatus"] = 2, 0
				if attached {
					item["state"], item["editStatus"] = 1, 1
				}
			}
			for field, source := range map[string]string{"rfid": "rfid", "state": "rfidState", "editStatus": "editStatus"} {
				if value, ok := port[source]; ok {
					item[field] = value
				}
			}
			materials = append(materials, item)
		}
		entry := map[string]any{"id": address, "state": 1, "type": 0, "materials": materials}
		if humidity, ok := box["humidity"]; ok {
			entry["humidity"] = humidity
		}
		if _, ok := box["cfsTemp"]; ok {
			for _, native := range c.Boxes {
				if native.Address == address {
					entry["temp"] = *native.Temperature
					break
				}
			}
		}
		materialBoxes = append(materialBoxes, entry)
	}
	return map[string]any{"materialBoxs": materialBoxes}
}

func (c nativeCFS) port(id string, slot nativeCFSSlot) map[string]any {
	port := map[string]any{"cId": id}
	if compat := slot.Compatibility; compat != nil {
		port["rfid"], port["rfidState"], port["editStatus"], port["state"] = compat.RFID, compat.RFIDState, compat.EditStatus, compat.State
		if !slot.External {
			port["scrap"] = compat.Scrap
		}
		if compat.Progress != nil && *compat.Progress >= 0 && *compat.Progress <= 1 {
			port["filamentProgress"] = *compat.Progress
		}
	}
	if slot.Present != nil {
		port["attach"] = *slot.Present
	}
	if slot.Compatibility != nil && slot.Compatibility.Attach != nil {
		port["attach"] = *slot.Compatibility.Attach
	}
	if c.LoadedSlot != nil {
		port["selected"] = *slot.Index == *c.LoadedSlot
	}
	if slot.Material != "" {
		port["filamentType"] = slot.Material
	}
	if minimum, maximum, ok := cfsTargetRange(slot.TargetTemperature); ok {
		port["nozzleTempMin"], port["nozzleTempMax"] = minimum, maximum
	}
	if slot.Compatibility == nil {
		for key, value := range map[string]string{"cBrandName": slot.Brand, "name": slot.Name} {
			if value != "" && len(value) <= 128 && strings.IndexFunc(value, unicode.IsControl) == -1 {
				port[key] = value
			}
		}
	}
	color := strings.TrimPrefix(strings.ToUpper(slot.Color), "#")
	if len(color) == 6 && strings.IndexFunc(color, func(r rune) bool {
		return !strings.ContainsRune("0123456789ABCDEF", r)
	}) == -1 {
		port["filamentsColor"] = "#FF" + color
	}
	rfidReading := slot.RFIDReading
	if rfidReading == nil {
		rfidReading = slot.RFIDRefreshActive
	}
	if !slot.External && rfidReading != nil {
		port["state"] = 0
		if *rfidReading {
			port["state"] = 1
		}
	}
	if !slot.External && slot.RFIDPercent != nil && *slot.RFIDPercent >= 0 && *slot.RFIDPercent <= 100 {
		port["filamentProgress"] = *slot.RFIDPercent / 100
	}
	return port
}

const nativeRFIDFields = "rfid_insert_reading_enabled,rfid_startup_reading_enabled"

type cfsRFIDSettings struct {
	Insertion *bool `json:"rfid_insert_reading_enabled"`
	Startup   *bool `json:"rfid_startup_reading_enabled"`
}

func (s cfsRFIDSettings) cloudSettings() map[string]int {
	settings := make(map[string]int, 2)
	for key, enabled := range map[string]*bool{"cAutoFeed": s.Insertion, "cSelfTest": s.Startup} {
		if enabled != nil {
			settings[key] = 0
			if *enabled {
				settings[key] = 1
			}
		}
	}
	return settings
}

func (m *moonraker) cfsSwitchSettings(ctx context.Context, controls registration.ControlConfig) map[string]int {
	if controls.PeripheralProfile == "stock-k2" {
		return m.cfsPreloadSettings(ctx)
	}
	var status struct{ Box cfsRFIDSettings }
	if m.query(ctx, url.Values{"box": {nativeRFIDFields}}, &status) != nil {
		return nil
	}
	return status.Box.cloudSettings()
}

func (m *moonraker) cfsPreloadSettings(ctx context.Context) map[string]int {
	var status struct {
		Box struct {
			Settings map[string]int `json:"cloud_cfs_settings"`
		}
	}
	if m.query(ctx, url.Values{"box": {"cloud_cfs_settings"}}, &status) != nil {
		return nil
	}
	return validCFSPreloadSettings(status.Box.Settings)
}

func validCFSPreloadSettings(raw map[string]int) map[string]int {
	settings := make(map[string]int)
	for _, name := range []string{"cAutoFeed", "cSelfTest", "cAutoUpdateFilament"} {
		if value, exists := raw[name]; exists && (value == 0 || value == 1) {
			settings[name] = value
		}
	}
	return settings
}

func (d *rpcDispatcher) readRPC(ctx context.Context, params map[string]json.RawMessage) []byte {
	if len(params) != 1 {
		return controlReply(false)
	}
	if d.cfg.Printer.Controls.BackendProfile == "stock-k2" && string(params["cfsList"]) == "1" {
		var status struct{ Box json.RawMessage }
		if d.backend.query(ctx, url.Values{"box": {stockCFSFields}}, &status) == nil {
			if inventory, _ := stockCFSInventory(status.Box); inventory != nil {
				return rpcDataReply(inventory)
			}
		}
		return controlReply(false)
	}
	if !d.cfg.Printer.Controls.NativeCFS {
		return controlReply(false)
	}
	if raw, exists := params["cId"]; exists {
		return d.slotDetail(ctx, raw)
	}
	if string(params["cfsList"]) != "1" && string(params["cfsInfo"]) != "1" {
		return controlReply(false)
	}
	inventory, err := d.backend.cfsInventory(ctx, d.cfg.Printer.Controls.CFSModel)
	if err != nil {
		return controlReply(false)
	}
	if string(params["cfsInfo"]) == "1" {
		delete(inventory, "cfsList")
		delete(inventory, "rackFilament")
		delete(inventory, "same_material")
		if d.cfg.Printer.Controls.PeripheralProfile == "stock-k2" {
			for _, key := range []string{"cAutoFeed", "cSelfTest", "cAutoUpdateFilament"} {
				inventory[key] = 0
			}
		}
		for key, value := range d.backend.cfsSwitchSettings(ctx, d.cfg.Printer.Controls) {
			inventory[key] = value
		}
	}
	return rpcDataReply(inventory)
}

func rpcDataReply(inventory map[string]any) []byte {
	reply := make(map[string]any, len(inventory)+2)
	for key, value := range inventory {
		reply[key] = value
	}
	reply["code"], reply["result"] = 0, inventory
	body, err := json.Marshal(reply)
	if err != nil || len(body) > maxRPCBody {
		return controlReply(false)
	}
	return body
}
