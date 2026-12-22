package main

import (
	"context"
	"encoding/json"
)

func lanFilamentCommand(raw json.RawMessage) (phase int, slot any) {
	var command struct{ BoxID, MaterialID, IsFeed *int }
	if json.Unmarshal(raw, &command) != nil || command.BoxID == nil || command.MaterialID == nil || command.IsFeed == nil {
		return 0, nil
	}
	box, material := *command.BoxID, *command.MaterialID
	if box < 0 || box > 4 || material < 0 || material > 3 || (box == 0 && material != 0) {
		return 0, nil
	}
	switch *command.IsFeed {
	case 1:
		phase = 1
	case 0:
		phase = 11
	default:
		return 0, nil
	}
	if box == 0 {
		return phase, "external"
	}
	return phase, (box-1)*4 + material
}

func (l *lanService) startFilament(ctx context.Context, raw json.RawMessage) map[string]any {
	phase, slot := lanFilamentCommand(raw)
	if phase == 0 {
		return lanFailure(400, "Invalid LAN filament request")
	}
	action := "load"
	if phase == 11 {
		action = "unload"
	}

	if !l.cfsControlsReady() {
		return lanFailure(400, "LAN filament request is unavailable")
	}
	if !l.backend.submitCFSOperation(ctx, action, slot, 0) {
		return lanFailure(400, "Klipper did not accept the filament request")
	}
	l.requestStatusRefresh(true)
	return nil
}

func (l *lanService) cfsControlsReady() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	state, ready := l.status["state"].(int)
	return ready && l.status["connect"] == 1 && (state == 0 || state == 2 || state == 4) &&
		selectedBackend(l.cfg.Printer.Controls).CFSSchema == "native-v1"
}

func (l *lanService) filamentReadback() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	state, _ := l.status["feedState"].(int)
	switch state {
	case 1, 2, 11, 12, 13:
		return state
	default:
		return 0
	}
}

func (l *lanService) startRFIDRefresh(ctx context.Context, raw json.RawMessage) map[string]any {
	var command struct{ BoxID, MaterialID *int }
	if json.Unmarshal(raw, &command) != nil || command.BoxID == nil || command.MaterialID == nil ||
		*command.BoxID < 1 || *command.BoxID > 4 || *command.MaterialID < 0 || *command.MaterialID > 3 {
		return rfidLANReply(-1, "Invalid LAN RFID refresh request")
	}
	slot := (*command.BoxID-1)*4 + *command.MaterialID
	if !l.cfsControlsReady() || !l.backend.submitCFSOperation(ctx, "rfid_refresh", slot, 0) {
		return rfidLANReply(-1, "Klipper did not accept the RFID refresh")
	}
	l.requestStatusRefresh(true)
	return nil
}

func rfidLANReply(code int, message string) map[string]any {
	reply := map[string]any{"cmd": "refreshBox", "result": map[string]int{"code": code}}
	if message != "" {
		reply["err"] = lanFailure(409, message)["err"]
	}
	return reply
}
