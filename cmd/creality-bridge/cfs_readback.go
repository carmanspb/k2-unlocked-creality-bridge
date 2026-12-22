package main

import (
	"context"
	"slices"
	"sync"
)

type cfsReadback struct {
	mu      sync.Mutex
	pending []cfsPending
}

type cfsPending struct {
	id        string
	action    string
	announced bool
	failures  int
}

func (r *cfsReadback) add(id, action string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if slices.ContainsFunc(r.pending, func(p cfsPending) bool { return p.id == id }) {
		return
	}
	// Klipper retains a bounded history. Prefer current requests if polling
	// was disconnected while a series of short operations finished.
	const limit = 32
	if len(r.pending) >= limit {
		r.pending = slices.Delete(r.pending, 0, 1)
	}
	r.pending = append(r.pending, cfsPending{id: id, action: action})
}

func (r *cfsReadback) active() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.pending) != 0
}

// Run once per printer snapshot, before publishing it to either client.
func (m *moonraker) reportCFSReadback(ctx context.Context, attrs map[string]any) {
	r := &m.cfsReadback
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.pending) == 0 {
		return
	}

	pending := &r.pending[0]
	phase := 1
	if pending.action == "unload" {
		phase = 11
	}
	if pending.action != "rfid_refresh" {
		attrs["feedState"] = phase
		if !pending.announced {
			// Even a request which finishes before the first poll needs an
			// observable busy-to-terminal transition.
			pending.announced = true
			return
		}
	}

	reply, err := m.cfsAPI(ctx, "result", map[string]any{"request_id": pending.id})
	if err != nil || reply.Operation.ID != pending.id {
		pending.failures++
		if pending.failures >= 3 {
			pending.finish(attrs, "unavailable")
			r.pending = slices.Delete(r.pending, 0, 1)
		}
		return
	}
	pending.failures = 0
	switch reply.Operation.State {
	case "accepted", "running", "resolving_metadata":
		if pending.action != "rfid_refresh" {
			reply.Operation.reportFilamentPhase(attrs, phase)
		}
	default:
		pending.finish(attrs, reply.Operation.State)
		if pending.action == "unload" && reply.Operation.Error.Message == "[BOX]: Loaded slot changed before unload" {
			attrs["_cfsOperationError"] = "The selected slot is no longer loaded"
		}
		r.pending = slices.Delete(r.pending, 0, 1)
	}
}

func (p cfsPending) finish(attrs map[string]any, state string) {
	if p.action == "rfid_refresh" {
		code := -1
		if state == "succeeded" {
			code = 0
		}
		attrs["_lanRFIDResult"] = code
	}
	if state == "succeeded" {
		switch p.action {
		case "load":
			attrs["feedState"] = 3
		case "unload":
			attrs["feedState"] = 14
		}
		return
	}
	if p.action != "rfid_refresh" {
		attrs["feedState"] = 0
	}
	switch state {
	case "waiting_for_user":
		attrs["_cfsOperationError"] = "The CFS operation is waiting for action at the printer"
	case "unavailable":
		attrs["_cfsOperationError"] = "Klipper's CFS operation result is unavailable"
	default:
		attrs["_cfsOperationError"] = "Klipper could not complete the CFS operation"
	}
}

func (op cfsOperation) reportFilamentPhase(frame map[string]any, phase int) {
	for _, step := range op.Progress.Steps {
		if step.State != "active" {
			continue
		}
		if step.Temperature != nil && *step.Temperature >= 0 && *step.Temperature <= 1000 {
			frame["feedStateTemp2"] = *step.Temperature
		}
		switch step.Name {
		case "heat", "temperature":
			frame["feedState"] = phase
		case "cut":
			if phase == 11 {
				frame["feedState"] = 12
			}
		case "load", "insert", "purge", "unload", "pull":
			if phase == 11 {
				frame["feedState"] = 13
			} else {
				frame["feedState"] = 2
			}
		}
		return
	}
}

func reportCloudCFSError(attrs, previous map[string]any) {
	message, _ := attrs["_cfsOperationError"].(string)
	delete(attrs, "_cfsOperationError")
	delete(attrs, "_lanRFIDResult")
	if message != "" {
		attrs["err"] = map[string]any{"errcode": 409, "key": 0, "value": message}
	} else if attrs != nil && previous["err"] != nil {
		attrs["err"] = map[string]any{"errcode": 0, "key": 0, "value": ""}
	}
}
