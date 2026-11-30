package main

import (
	"encoding/json"
	"strconv"
	"strings"
)

const stockCFSFields = "filament,state,auto_refill,enable,filament_useup,same_material,map,T1,T2,T3,T4"

type stockCFSUnit struct {
	State, Type string
	Serial      string `json:"sn"`
	Humidity    string `json:"dry_and_humidity"`
	Temperature string
	Brands      []string `json:"vender"`
	Materials   []string `json:"material_type"`
	Colors      []string `json:"color_value"`
}

func stockCFSInventory(raw json.RawMessage) (map[string]any, map[string]any) {
	var source struct {
		Enable         *int
		AutoRefill     *int `json:"auto_refill"`
		T1, T2, T3, T4 stockCFSUnit
	}
	if json.Unmarshal(raw, &source) != nil || source.Enable == nil || *source.Enable < 0 || *source.Enable > 1 {
		return nil, nil
	}
	boxes := make([]map[string]any, 0, 4)
	var native nativeCFS
	model := ""
	for index, unit := range []stockCFSUnit{source.T1, source.T2, source.T3, source.T4} {
		if unit.State != "connect" {
			continue
		}
		address := index + 1
		ports := make([]map[string]any, 0, 4)
		for slot := range 4 {
			material := nativeCFSSlot{}
			if slot < len(unit.Materials) {
				material.Material = unit.Materials[slot]
			}
			if slot < len(unit.Brands) {
				material.Brand = unit.Brands[slot]
			}
			if slot < len(unit.Colors) {
				material.Color = unit.Colors[slot]
			}
			ports = append(ports, native.port("T"+strconv.Itoa(address)+string(rune('A'+slot)), material))
		}
		box := map[string]any{"portList": ports}
		if unit.Type != "" {
			box["type"] = unit.Type
			if model == "" {
				model = unit.Type
			}
		}
		if unit.Serial != "" {
			box["sn"] = unit.Serial
		}
		digits := strings.TrimRightFunc(unit.Humidity, func(r rune) bool { return r < '0' || r > '9' })
		if value, err := strconv.Atoi(digits); err == nil && value >= 0 && value <= 100 {
			box["humidity"] = value
		}
		if value, err := strconv.ParseFloat(unit.Temperature, 64); err == nil && value >= -100 && value <= 150 {
			box["cfsTemp"] = cfsWireDecimal(value)
			native.Boxes = append(native.Boxes, nativeCFSBox{Address: address, Temperature: &value})
		}
		boxes = append(boxes, box)
	}
	result := map[string]any{"cfsList": boxes}
	if source.AutoRefill != nil && (*source.AutoRefill == 0 || *source.AutoRefill == 1) {
		result["autoRefill"] = *source.AutoRefill
	}
	if model != "" {
		result["cfsName"] = model
	}
	return result, native.legacyBoxes(boxes)
}
