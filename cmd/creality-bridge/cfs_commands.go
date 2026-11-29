package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode"
)

type cfsAPIReply struct {
	OK       bool
	Version  int    `json:"api_version"`
	Ready    bool   `json:"backend_ready"`
	NextID   string `json:"next_request_id"`
	Topology string
	Revision string
	Profile  struct {
		Brand, Name, Material, Color string
	}
	Operation struct {
		ID    string `json:"request_id"`
		State string
	}
}

func (m *moonraker) cfsAPI(ctx context.Context, action string, params map[string]any) (cfsAPIReply, error) {
	var result cfsAPIReply
	params["api_version"] = 1
	body, err := json.Marshal(map[string]any{"request": params})
	if err != nil {
		return result, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.baseURL+"/printer/box/api/"+action, bytes.NewReader(body))
	if err != nil {
		return result, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		return result, errors.New("CFS response unavailable")
	}
	defer resp.Body.Close()
	const limit = 1024 * 1024
	var response struct{ Result cfsAPIReply }
	reply, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || resp.StatusCode != http.StatusOK || len(reply) > limit || json.Unmarshal(reply, &response) != nil ||
		!response.Result.OK || response.Result.Version != 1 {
		return result, errors.New("CFS request was not acknowledged")
	}
	return response.Result, nil
}

func cfsSlot(raw json.RawMessage) (string, any, bool) {
	var id string
	if json.Unmarshal(raw, &id) != nil {
		return "", nil, false
	}
	if id == "R1A" || id == "T0A" {
		return id, "external", true
	}
	if len(id) == 3 && id[0] == 'T' && id[1] >= '1' && id[1] <= '4' && id[2] >= 'A' && id[2] <= 'D' {
		return id, int(id[1]-'1')*4 + int(id[2]-'A'), true
	}
	return "", nil, false
}

func (d *rpcDispatcher) cfsCommand(ctx context.Context, params map[string]json.RawMessage) bool {
	if !d.cfg.Printer.Controls.NativeCFS {
		return false
	}
	if raw := params["feed"]; raw != nil {
		action := "unload"
		switch string(raw) {
		case "1":
			action = "load"
		case "0":
		default:
			return false
		}
		fields := 1
		var slot any = "external"
		if raw := params["cId"]; raw != nil {
			var valid bool
			_, slot, valid = cfsSlot(raw)
			if !valid {
				return false
			}
			fields++
		}
		var temperature *int
		if raw := params["feedStateTemp2"]; raw != nil {
			if json.Unmarshal(raw, &temperature) != nil || temperature == nil ||
				*temperature < 0 || *temperature > 1000 {
				return false
			}
			fields++
		}
		if len(params) != fields {
			return false
		}
		target := 0
		if temperature != nil {
			target = *temperature
		}
		return d.submitFilament(ctx, action, slot, target)
	}
	_, slot, ok := cfsSlot(params["cId"])
	if !ok {
		return false
	}
	if len(params) == 2 && string(params["cRFIDRefresh"]) == "1" && slot != "external" {
		return d.submitFilament(ctx, "rfid_refresh", slot, 0)
	}
	if len(params) != 8 {
		return false
	}
	for _, key := range []string{"nozzleTempMin", "nozzleTempMax", "cPressureAdvance"} {
		if string(params[key]) != `""` {
			return false
		}
	}
	changes := make(map[string]string, 4)
	for _, field := range []struct {
		cloud, native string
		limit         int
	}{
		{"cBrandName", "brand", 128}, {"name", "name", 128},
		{"filamentType", "material", 64}, {"filamentsColor", "color", 9},
	} {
		var value *string
		if json.Unmarshal(params[field.cloud], &value) != nil || value == nil ||
			len(*value) > field.limit || strings.IndexFunc(*value, unicode.IsControl) >= 0 {
			return false
		}
		if field.native == "color" && *value != "" {
			color := strings.TrimPrefix(strings.ToUpper(*value), "#")
			if len(color) == 8 && strings.HasPrefix(color, "FF") {
				color = color[2:]
			}
			if len(color) != 6 || strings.Trim(color, "0123456789ABCDEF") != "" {
				return false
			}
			*value = color
		}
		changes[field.native] = *value
	}
	profile, err := d.backend.cfsAPI(ctx, "profile", map[string]any{"slot": slot})
	if err != nil || profile.Topology == "" || profile.Revision == "" {
		return false
	}
	_, err = d.backend.cfsAPI(ctx, "profile", map[string]any{
		"slot": slot, "changes": changes, "if_revision": profile.Revision, "topology": profile.Topology,
	})
	return err == nil
}

func (d *rpcDispatcher) submitFilament(ctx context.Context, action string, slot any, temperature int) bool {
	info, err := d.backend.cfsAPI(ctx, "info", map[string]any{})
	if err != nil || !info.Ready || info.Topology == "" || info.NextID == "" {
		return false
	}
	params := map[string]any{"operation": action, "slot": slot, "topology": info.Topology, "request_id": info.NextID}
	if temperature > 0 {
		params["temperature"] = temperature
	}
	reply, err := d.backend.cfsAPI(ctx, "submit", params)
	return err == nil && reply.Operation.ID == info.NextID &&
		(reply.Operation.State == "accepted" || reply.Operation.State == "running" || reply.Operation.State == "succeeded")
}

func (d *rpcDispatcher) slotDetail(ctx context.Context, raw json.RawMessage) []byte {
	id, slot, ok := cfsSlot(raw)
	if !ok {
		return controlReply(false)
	}
	response, err := d.backend.cfsAPI(ctx, "profile", map[string]any{"slot": slot})
	if err != nil {
		return controlReply(false)
	}
	profile := response.Profile
	color := strings.TrimPrefix(strings.ToUpper(profile.Color), "#")
	if color != "" {
		color = "#FF" + color
	}
	return rpcDataReply(map[string]any{
		"cId": id, "cBrandName": profile.Brand, "name": profile.Name, "filamentType": profile.Material,
		"filamentsColor": color, "nozzleTempMin": "", "nozzleTempMax": "", "cPressureAdvance": "",
	})
}
