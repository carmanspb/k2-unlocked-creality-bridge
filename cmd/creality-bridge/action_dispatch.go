package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

func actionRPC(body []byte) bool {
	method, params, ok := decodeRPC(body)
	if !ok || method != "set" || catalogRead(body) {
		return false
	}
	if len(params) == 1 && string(params["autohome"]) == "0" {
		return true
	}
	var command string
	if len(params) == 1 && json.Unmarshal(params["gcodeCmd"], &command) == nil {
		return longPrinterScript(command)
	}
	return json.Unmarshal(params["opGcodeFile"], &command) == nil && strings.HasPrefix(command, "printbox:")
}

func lanAsyncAction(req lanRequest) bool {
	if req.Method != "set" {
		return false
	}
	if len(req.Params) == 1 {
		for _, key := range []string{"autohome", "setPosition", "colorMatch", "multiColorPrint"} {
			if req.Params[key] != nil {
				return true
			}
		}
	}
	var command string
	return json.Unmarshal(req.Params["opGcodeFile"], &command) == nil && strings.HasPrefix(command, "printprt:")
}

// Retain the synchronous result and deduplication, while allowing urgent
// controls to run without waiting for homing or print preparation to finish.
func (d *rpcDispatcher) dispatchActionLocked(ctx context.Context, id string, fingerprint [32]byte, method string, params map[string]json.RawMessage) (string, []byte, [][]byte) {
	if len(d.pending) >= 8 {
		return responsePrefix + id, controlReply(false), nil
	}
	if d.pending == nil {
		d.pending = make(map[string]*catalogPending)
	}
	pending := &catalogPending{fingerprint: fingerprint, done: make(chan struct{})}
	d.pending[id] = pending
	work := &rpcDispatcher{cfg: d.cfg, backend: d.backend, transfers: d.transfers, video: d.video, uploader: d.uploader, statusRefresh: d.statusRefresh}
	d.mu.Unlock()
	lease, admitted := d.backend.newAction(ctx)
	if admitted {
		defer lease.release()
	}
	d.actionMu.Lock()
	var reply []byte
	var attributes [][]byte
	if !admitted || lease.ctx.Err() != nil {
		reply = controlReply(false)
	} else {
		reply, attributes = work.execute(lease.ctx, method, params)
	}
	d.actionMu.Unlock()
	if work.catalogVersion.Load() != 0 {
		generation := d.catalogVersion.Add(1)
		if cached := work.catalogCache.Load(); cached != nil {
			d.storeCatalog(generation, cached.files)
		}
	}
	d.fanReadbacks.Or(work.fanReadbacks.Load())
	if errors.Is(work.actionErr, errActionUncertain) {
		reply = uncertainActionReply()
	}
	d.mu.Lock()
	d.remember(id, rpcReply{fingerprint: fingerprint, body: reply, attributes: attributes})
	delete(d.pending, id)
	close(pending.done)
	return responsePrefix + id, reply, attributes
}

func (d *rpcDispatcher) actionResult(err error) bool {
	d.actionErr = err
	return err == nil
}

func uncertainActionReply() []byte {
	return []byte(`{"code":-1,"err":{"errcode":504,"key":0,"value":"Command result unknown; check printer state before retrying"}}`)
}

func longPrinterScript(command string) bool {
	command = strings.ToUpper(strings.TrimSpace(command))
	for _, name := range []string{"G0", "G1", "G28"} {
		if command == name {
			return true
		}
		if tail, ok := strings.CutPrefix(command, name); ok && len(tail) > 0 {
			c := tail[0]
			if c == ' ' || c == '\t' || (c >= 'A' && c <= 'Z') {
				return true
			}
		}
	}
	fields := strings.Fields(command)
	return len(fields) > 0 && (fields[0] == "SDCARD_PRINT_FILE" || fields[0] == "BOX_PRINT_START")
}

type actionLeaseKey struct{}
type actionLease struct {
	ctx     context.Context
	release func()
	epoch   uint64
}

// Leases cover queued and running actions from every transport. The same
// gate used by Stop prevents admission until backend cancellation finishes.
func (m *moonraker) newAction(parent context.Context) (*actionLease, bool) {
	if lease, ok := parent.Value(actionLeaseKey{}).(*actionLease); ok {
		return &actionLease{ctx: lease.ctx, release: func() {}, epoch: lease.epoch}, true
	}
	m.actionGate.Lock()
	defer m.actionGate.Unlock()
	if len(m.actions) >= 32 || parent.Err() != nil {
		return nil, false
	}
	ctx, cancel := context.WithCancel(parent)
	lease := &actionLease{epoch: m.actionEpoch}
	lease.ctx = context.WithValue(ctx, actionLeaseKey{}, lease)
	if m.actions == nil {
		m.actions = make(map[*actionLease]context.CancelFunc)
	}
	m.actions[lease] = cancel
	stop := context.AfterFunc(ctx, func() { m.removeAction(lease) })
	lease.release = func() { stop(); cancel(); m.removeAction(lease) }
	return lease, true
}

func (m *moonraker) removeAction(lease *actionLease) {
	m.actionGate.Lock()
	defer m.actionGate.Unlock()
	delete(m.actions, lease)
}
