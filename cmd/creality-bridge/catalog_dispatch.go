package main

import (
	"context"
	"encoding/json"
)

type catalogPending struct {
	fingerprint [32]byte
	done        chan struct{}
}

// Catalog requests retain their first-reply thumbnails and hosted preview wait,
// but run separately from printer controls. Only read-only file-page requests
// use this lane; mutations keep the original serialized command path.
func catalogRead(body []byte) bool {
	method, params, ok := decodeRPC(body)
	return ok && len(params) == 1 && (params["reqGcodeFile"] != nil ||
		(method == "get" && params["pFileList"] != nil))
}

// Called with mu held and returns with it held. A reservation preserves RPC
// deduplication while backend work runs without the config/history lock.
func (d *rpcDispatcher) dispatchCatalogLocked(ctx context.Context, id string, fingerprint [32]byte, method string, params map[string]json.RawMessage) (string, []byte, [][]byte) {
	if len(d.pending) >= 8 {
		return responsePrefix + id, controlReply(false), nil
	}
	if d.pending == nil {
		d.pending = make(map[string]*catalogPending)
	}
	pending := &catalogPending{fingerprint: fingerprint, done: make(chan struct{})}
	d.pending[id] = pending
	work := &rpcDispatcher{cfg: d.cfg, backend: d.backend, video: d.video, uploader: d.uploader}
	d.mu.Unlock()
	d.catalogMu.Lock()
	generation := d.catalogVersion.Load()
	if generation == d.catalogGeneration {
		work.tkCatalog = d.tkCatalog
	}
	reply, attributes, _ := work.fileRPC(ctx, method, params)
	if generation == d.catalogVersion.Load() {
		d.tkCatalog, d.catalogGeneration = work.tkCatalog, generation
	}
	d.catalogMu.Unlock()
	d.mu.Lock()
	d.remember(id, rpcReply{fingerprint: fingerprint, body: reply, attributes: attributes, readOnly: true})
	delete(d.pending, id)
	close(pending.done)
	return responsePrefix + id, reply, attributes
}
