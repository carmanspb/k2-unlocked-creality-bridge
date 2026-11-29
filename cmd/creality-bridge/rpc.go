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
	body        []byte
	attributes  [][]byte
}

type rpcDispatcher struct {
	mu        sync.Mutex
	completed map[string]rpcReply
	order     [rpcHistorySize]string
	next      int
	tkCatalog []gcodeFile
	backend   *moonraker
	cfg       registration.Config
	transfers *cloudTransfers
	video     *cloudVideo
	uploader  *timelapseUploads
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
	if ctx.Err() != nil {
		return "", nil, nil
	}
	if previous, exists := d.completed[id]; exists {
		if previous.fingerprint != fingerprint {
			return response, controlReply(false), nil
		}
		return response, previous.body, previous.attributes
	}

	method, params, ok := decodeRPC(body)
	if !ok {
		return response, controlReply(false), nil
	}
	if reply, publications, handled := d.fileRPC(ctx, method, params); handled {
		if method == "get" || params["reqGcodeFile"] != nil {
			return response, reply, publications
		}
		d.remember(id, rpcReply{fingerprint: fingerprint, body: reply, attributes: publications})
		return response, reply, publications
	}
	if method == "get" && params["getElapseInfor"] != nil {
		return response, d.timelapsePage(ctx, params), nil
	}
	if method == "get" {
		return response, d.readRPC(ctx, params), nil
	}
	if reply, publications, handled := d.preparationOptions(ctx, params); handled {
		d.remember(id, rpcReply{fingerprint: fingerprint, body: reply, attributes: publications})
		return response, reply, publications
	}

	reply := controlReply(false)
	if d.video != nil && d.video.recognizes(params) {
		reply = d.video.command(params)
	} else {
		reply = controlReply(d.control(ctx, params))
	}
	d.remember(id, rpcReply{fingerprint: fingerprint, body: reply})
	return response, reply, nil
}

func (d *rpcDispatcher) remember(id string, reply rpcReply) {
	delete(d.completed, d.order[d.next])
	d.order[d.next] = id
	d.next = (d.next + 1) % len(d.order)
	d.completed[id] = reply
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
			return d.backend.printAction(ctx, "resume") == nil
		case "pause:1":
			return d.backend.printAction(ctx, "pause") == nil
		case "stop:1":
			if d.transfers != nil {
				d.transfers.stop()
			}
			return d.backend.printAction(ctx, "cancel") == nil
		case "stop:0", "stop:2":
			return true
		}
		return d.setting(ctx, key, raw)
	}
	return false
}
