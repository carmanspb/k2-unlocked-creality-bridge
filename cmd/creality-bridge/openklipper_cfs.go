package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"time"
)

const openCFSFields = "fitted,online,humidity,temperature,active_slot"

type openCFSStatus struct {
	Fitted, Online        *bool
	Humidity, Temperature *float64
	ActiveSlot            string `json:"active_slot"`
}

type openCFSSlot struct {
	Type, Name, Brand, Color string
	Loaded                   *bool
	MinTemp                  *int     `json:"min_temp"`
	MaxTemp                  *int     `json:"max_temp"`
	PressureAdvance          *float64 `json:"pressure_advance"`
}

type openSlotProfiles struct {
	Slots    map[string]openCFSSlot
	Revision *int
}

type openCFS struct {
	Box     openCFSStatus    `json:"k2_cfs"`
	Profile openSlotProfiles `json:"hark_cfs_slots"`
}

type openSlotCache struct {
	profile       openSlotProfiles
	readAt        time.Time
	controller    json.RawMessage
	lastInventory map[string]any
	lastBoxes     map[string]any
}

func (c *openSlotCache) queryFields(now time.Time) string {
	if c == nil {
		return "slots"
	}
	if c.profile.Revision == nil || now.Sub(c.readAt) >= 30*time.Second {
		return "revision,slots"
	}
	return "revision"
}

func (c *openSlotCache) resolve(ctx context.Context, backend *moonraker, raw json.RawMessage, now time.Time) openSlotProfiles {
	var report openSlotProfiles
	if json.Unmarshal(raw, &report) != nil {
		return openSlotProfiles{}
	}
	if c == nil {
		return report
	}
	if report.Slots != nil {
		c.store(report, now)
	} else if report.Revision != nil && c.profile.Revision != nil && *report.Revision != *c.profile.Revision {
		var refreshed struct {
			Profile openSlotProfiles `json:"hark_cfs_slots"`
		}
		if backend.query(ctx, url.Values{"hark_cfs_slots": {"revision,slots"}}, &refreshed) == nil &&
			refreshed.Profile.Slots != nil {
			c.store(refreshed.Profile, now)
		}
	}
	return c.profile
}

func (c *openSlotCache) store(profile openSlotProfiles, now time.Time) {
	c.profile, c.readAt = profile, now
	c.controller, c.lastInventory, c.lastBoxes = nil, nil, nil
}

// The returned inventory is read-only. An ordinary status poll and the MQTT
// attribute cache can share it until either backend input changes.
func (c *openSlotCache) wireInventory(controller json.RawMessage, profile openSlotProfiles) (map[string]any, map[string]any) {
	if len(profile.Slots) == 0 {
		return nil, nil
	}
	if c != nil && c.controller != nil && bytes.Equal(c.controller, controller) {
		return c.lastInventory, c.lastBoxes
	}
	open := openCFS{Profile: profile}
	if json.Unmarshal(controller, &open.Box) != nil {
		return nil, nil
	}
	inventory, boxes := open.inventory()
	if c != nil && inventory != nil {
		c.controller, c.lastInventory, c.lastBoxes = controller, inventory, boxes
	}
	return inventory, boxes
}

func (s openCFS) inventory() (map[string]any, map[string]any) {
	if s.Box.Fitted == nil || s.Box.Online == nil || len(s.Profile.Slots) == 0 {
		return nil, nil
	}
	boxes := make([]map[string]any, 0, 1)
	var physical nativeCFS
	selected := s.Box.ActiveSlot
	if *s.Box.Fitted && *s.Box.Online {
		ports := make([]map[string]any, 0, 4)
		for _, letter := range []string{"A", "B", "C", "D"} {
			slot, ok := s.Profile.Slots[letter]
			if !ok {
				return nil, nil
			}
			ports = append(ports, slot.port("T1"+letter, selected == letter, false))
		}
		box := map[string]any{"portList": ports}
		if h := s.Box.Humidity; h != nil && *h >= 0 && *h <= 100 {
			box["humidity"] = int(*h)
		}
		if t := s.Box.Temperature; t != nil && *t >= -100 && *t <= 150 {
			box["cfsTemp"] = cfsWireDecimal(*t)
			physical.Boxes = []nativeCFSBox{{Address: 1, Temperature: t}}
		}
		boxes = append(boxes, box)
	}
	result := map[string]any{"cfsList": boxes}
	if slot, ok := s.Profile.Slots["E"]; ok {
		result["rackFilament"] = slot.port("R1A", selected == "E", true)
	}
	return result, physical.legacyBoxes(boxes)
}

func (s openCFSSlot) port(id string, selected, external bool) map[string]any {
	index := 0
	slot := nativeCFSSlot{Index: &index, External: external, Brand: s.Brand, Name: s.Name, Material: s.Type, Color: s.Color}
	if !external {
		slot.Present = s.Loaded
	}
	port := (nativeCFS{}).port(id, slot)
	port["selected"] = selected
	return port
}

func (d *rpcDispatcher) readOpenCFS(ctx context.Context, params map[string]json.RawMessage) []byte {
	var status openCFS
	if err := d.backend.query(ctx, url.Values{"k2_cfs": {openCFSFields}, "hark_cfs_slots": {"slots"}}, &status); err != nil {
		return controlReply(false)
	}
	inventory, _ := status.inventory()
	if inventory == nil {
		return controlReply(false)
	}
	if string(params["cfsList"]) == "1" {
		return rpcDataReply(inventory)
	}
	var id string
	if json.Unmarshal(params["cId"], &id) != nil {
		return controlReply(false)
	}
	var key string
	switch id {
	case "R1A", "T0A":
		key = "E"
	case "T1A", "T1B", "T1C", "T1D":
		if !*status.Box.Fitted || !*status.Box.Online {
			return controlReply(false)
		}
		key = id[2:]
	default:
		return controlReply(false)
	}
	slot, ok := status.Profile.Slots[key]
	if !ok {
		return controlReply(false)
	}
	detail := slot.port(id, false, key == "E")
	delete(detail, "attach")
	delete(detail, "selected")
	for name, value := range map[string]*int{"nozzleTempMin": slot.MinTemp, "nozzleTempMax": slot.MaxTemp} {
		if value != nil && *value >= 0 && *value <= 500 {
			detail[name] = strconv.Itoa(*value)
		}
	}
	if value := slot.PressureAdvance; value != nil && *value >= 0 && *value <= 10 {
		detail["cPressureAdvance"] = strconv.FormatFloat(*value, 'f', -1, 64)
	}
	return rpcDataReply(detail)
}
