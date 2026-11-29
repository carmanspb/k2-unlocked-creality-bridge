package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"sync"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

const (
	maxRPCBody     = 64 * 1024
	rpcHistorySize = 1024
)

type rpcReply struct {
	fingerprint [32]byte
	success     bool
}

type rpcDispatcher struct {
	mu        sync.Mutex
	completed map[string]rpcReply
	order     [rpcHistorySize]string
	next      int
	backend   *moonraker
	cfg       registration.Config
}

func (d *rpcDispatcher) dispatch(ctx context.Context, topic string, retained bool, body []byte) (string, []byte) {
	id, valid := strings.CutPrefix(topic, requestPrefix)
	if !valid || retained || len(id) == 0 || len(id) > 10 || id[0] == '0' ||
		strings.IndexFunc(id, func(c rune) bool { return c < '0' || c > '9' }) >= 0 {
		return "", nil
	}
	if _, err := strconv.ParseInt(id, 10, 32); err != nil {
		return "", nil
	}
	response := responsePrefix + id
	if len(body) > maxRPCBody {
		return response, []byte(`{"code":-1}`)
	}
	fingerprint := sha256.Sum256(body)
	d.mu.Lock()
	defer d.mu.Unlock()
	if ctx.Err() != nil {
		return "", nil
	}
	if previous, exists := d.completed[id]; exists {
		return response, controlReply(previous.fingerprint == fingerprint && previous.success)
	}

	success := d.control(ctx, body)
	delete(d.completed, d.order[d.next])
	d.order[d.next] = id
	d.next = (d.next + 1) % len(d.order)
	d.completed[id] = rpcReply{fingerprint: fingerprint, success: success}
	return response, controlReply(success)
}

func controlReply(success bool) []byte {
	if success {
		return []byte(`{"code":0}`)
	}
	return []byte(`{"code":-1}`)
}

func (d *rpcDispatcher) control(ctx context.Context, body []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if open, _ := decoder.Token(); open != json.Delim('{') {
		return false
	}
	var method, operation string
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return false
		}
		switch key {
		case "method":
			if method != "" || decoder.Decode(&method) != nil || method != "set" {
				return false
			}
		case "params":
			if operation != "" {
				return false
			}
			if open, _ := decoder.Token(); open != json.Delim('{') {
				return false
			}
			key, err := decoder.Token()
			name, valid := key.(string)
			var value json.RawMessage
			if err != nil || !valid || decoder.Decode(&value) != nil {
				return false
			}
			if close, _ := decoder.Token(); close != json.Delim('}') {
				return false
			}
			operation = name + ":" + string(bytes.TrimSpace(value))
		default:
			return false
		}
	}
	if close, _ := decoder.Token(); close != json.Delim('}') || decoder.Decode(new(any)) != io.EOF || method != "set" {
		return false
	}
	switch operation {
	case "pause:0":
		return d.backend.printAction(ctx, "resume") == nil
	case "pause:1":
		return d.backend.printAction(ctx, "pause") == nil
	case "stop:1":
		return d.backend.printAction(ctx, "cancel") == nil
	case "stop:0", "stop:2":
		return true
	}
	key, raw, _ := strings.Cut(operation, ":")
	return d.setting(ctx, key, raw)
}
