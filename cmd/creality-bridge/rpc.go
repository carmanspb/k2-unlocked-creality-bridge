package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

const (
	maxRPCBody      = 64 * 1024
	rpcHistorySize  = 128
	rpcHistoryBytes = 256 * 1024
)

type rpcReply struct {
	fingerprint [32]byte
	body        []byte
	attributes  [][]byte
	readOnly    bool
}

type rpcDispatcher struct {
	actionMu          sync.Mutex
	actionErr         error
	mu                sync.Mutex
	catalogMu         sync.Mutex
	catalogVersion    atomic.Uint64
	catalogCache      atomic.Pointer[catalogSnapshot]
	pending           map[string]*catalogPending
	fanReadbacks      atomic.Uint32
	statusRefresh     chan struct{}
	backendCompatible bool
	completed         map[string]rpcReply
	order             []string
	cachedBytes       int
	tkCatalog         []gcodeFile
	backend           *moonraker
	cfg               registration.Config
	transfers         *cloudTransfers
	video             *cloudVideo
	uploader          *timelapseUploads
}

func (d *rpcDispatcher) dispatch(ctx context.Context, topic string, retained bool, body []byte) (string, []byte, [][]byte) {
	id, valid := strings.CutPrefix(topic, requestPrefix)
	if !valid || retained || len(id) == 0 || len(id) > 10 || id[0] == '0' ||
		strings.IndexFunc(id, func(c rune) bool { return c < '0' || c > '9' }) >= 0 {
		return "", nil, nil
	}
	if _, err := strconv.ParseInt(id, 10, 32); err != nil {
		return "", nil, nil
	}
	response := responsePrefix + id
	if len(body) > maxRPCBody {
		return response, controlReply(false), nil
	}
	fingerprint := sha256.Sum256(body)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cfg.Printer.BackendProfile != "" && !d.backendCompatible {
		return response, controlReply(false), nil
	}
	if pending := d.pending[id]; pending != nil {
		if pending.fingerprint != fingerprint {
			return response, controlReply(false), nil
		}
		d.mu.Unlock()
		select {
		case <-pending.done:
		case <-ctx.Done():
		}
		d.mu.Lock()
		if ctx.Err() != nil {
			return "", nil, nil
		}
	}
	if previous, exists := d.completed[id]; exists {
		if previous.fingerprint != fingerprint {
			return response, controlReply(false), nil
		}
		d.touch(id)
		return response, previous.body, previous.attributes
	}

	if ctx.Err() != nil {
		d.remember(id, rpcReply{fingerprint: fingerprint, body: controlReply(false)})
		return response, controlReply(false), nil
	}
	method, params, ok := decodeRPC(body)
	remember := func(reply []byte, publications [][]byte) (string, []byte, [][]byte) {
		d.remember(id, rpcReply{fingerprint: fingerprint, body: reply, attributes: publications,
			readOnly: method == "get" || params["reqGcodeFile"] != nil})
		return response, reply, publications
	}
	if !ok {
		return remember(controlReply(false), nil)
	}
	if catalogRead(body) {
		return d.dispatchCatalogLocked(ctx, id, fingerprint, method, params)
	}
	if actionRPC(body) {
		return d.dispatchActionLocked(ctx, id, fingerprint, method, params)
	}
	reply, publications := d.execute(ctx, method, params)
	return remember(reply, publications)
}

func (d *rpcDispatcher) execute(ctx context.Context, method string, params map[string]json.RawMessage) ([]byte, [][]byte) {
	d.actionErr = nil
	if reply, publications, handled := d.fileRPC(ctx, method, params); handled {
		return reply, publications
	}
	if method == "get" && params["getElapseInfor"] != nil {
		return d.timelapsePage(ctx, params), nil
	}
	if method == "get" {
		if len(params) == 1 && string(params["spaceInfo"]) == "1" {
			size, err := d.backend.storage.usableMiB(d.backend.temporaryDirectory, maxPrintBytes)
			if err != nil {
				return controlReply(false), nil
			}
			return rpcDataReply(map[string]any{"canUseSize": size}), nil
		}
		return d.readRPC(ctx, params), nil
	}
	if reply, publications, handled := d.preparationOptions(ctx, params); handled {
		return reply, publications
	}

	reply := controlReply(false)
	if d.video != nil && d.video.recognizes(params) {
		reply = d.video.command(params)
	} else {
		accepted := d.control(ctx, params)
		if accepted {
			d.requestStatusReadback()
		}
		reply = controlReply(accepted)
	}
	if errors.Is(d.actionErr, errActionUncertain) {
		return uncertainActionReply(), nil
	}
	return reply, nil
}

func (d *rpcDispatcher) touch(id string) {
	index := slices.Index(d.order, id)
	copy(d.order[index:], d.order[index+1:])
	d.order[len(d.order)-1] = id
}

func (r rpcReply) cost(id string) int {
	size := len(r.fingerprint) + len(responsePrefix) + len(id) + len(r.body)
	for _, publication := range r.attributes {
		size += len(attributesTopic) + len(publication)
	}
	return size
}

func (d *rpcDispatcher) remember(id string, reply rpcReply) {
	if d.completed == nil {
		d.completed = make(map[string]rpcReply)
	}
	d.completed[id] = reply
	d.order = append(d.order, id)
	d.cachedBytes += reply.cost(id)
	if len(d.order) > rpcHistorySize {
		d.evict(0)
	}
	for d.cachedBytes > rpcHistoryBytes {
		index := slices.IndexFunc(d.order, func(id string) bool { return d.completed[id].readOnly })
		d.evict(max(0, index))
	}
}

func (d *rpcDispatcher) evict(index int) {
	id := d.order[index]
	d.cachedBytes -= d.completed[id].cost(id)
	delete(d.completed, id)
	d.order = slices.Delete(d.order, index, index+1)
}

func controlReply(success bool) []byte {
	if success {
		return []byte(`{"code":0}`)
	}
	return []byte(`{"code":-1}`)
}

func decodeRPC(body []byte) (string, map[string]json.RawMessage, bool) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	envelope, ok := rpcObject(decoder)
	if !ok || len(envelope) != 2 || decoder.Decode(new(any)) != io.EOF {
		return "", nil, false
	}
	var method string
	if json.Unmarshal(envelope["method"], &method) != nil || (method != "set" && method != "get") {
		return "", nil, false
	}
	params, ok := rpcObject(json.NewDecoder(bytes.NewReader(envelope["params"])))
	return method, params, ok && len(params) != 0
}

func rpcObject(decoder *json.Decoder) (map[string]json.RawMessage, bool) {
	if open, _ := decoder.Token(); open != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || len(fields) >= 32 {
			return nil, false
		}
		if _, duplicate := fields[key]; duplicate {
			return nil, false
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return nil, false
		}
		fields[key] = value
	}
	close, err := decoder.Token()
	return fields, err == nil && close == json.Delim('}')
}

func (d *rpcDispatcher) control(ctx context.Context, params map[string]json.RawMessage) bool {
	if len(params) != 1 || params["feed"] != nil {
		return d.cfsCommand(ctx, params)
	}
	for key, value := range params {
		if key == "gcodeCmd" {
			return d.manualMotion(ctx, value)
		}
		if key == "ctrlVideoFiles" {
			return d.timelapseControl(ctx, value)
		}
		raw := string(bytes.TrimSpace(value))
		switch key + ":" + raw {
		case "autohome:0":
			return d.manualMotion(ctx, json.RawMessage(`"G28"`))
		case "pause:0":
			return d.actionResult(d.backend.printAction(ctx, "resume"))
		case "pause:1":
			return d.actionResult(d.backend.printAction(ctx, "pause"))
		case "stop:1":
			return d.actionResult(d.backend.printAction(ctx, "cancel"))
		case "stop:0", "stop:2":
			return true
		}
		return d.setting(ctx, key, raw)
	}
	return false
}
