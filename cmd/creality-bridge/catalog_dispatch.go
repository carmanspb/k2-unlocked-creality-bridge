package main

import (
	"context"
	"encoding/json"
)

type catalogSnapshot struct {
	generation uint64
	files      []gcodeFile
}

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
	// Bind this read to the generation at reservation, before a mutation can
	// begin while it waits for another catalog request.
	generation := d.catalogVersion.Load()
	d.mu.Unlock()
	d.catalogMu.Lock()
	if cached := d.catalogCache.Load(); cached != nil && cached.generation == generation {
		work.tkCatalog = cached.files
	}
	reply, attributes, _ := work.fileRPC(ctx, method, params)
	d.storeCatalog(generation, work.tkCatalog)
	d.catalogMu.Unlock()
	d.mu.Lock()
	d.remember(id, rpcReply{fingerprint: fingerprint, body: reply, attributes: attributes, readOnly: true})
	delete(d.pending, id)
	close(pending.done)
	return responsePrefix + id, reply, attributes
}

// A delayed read must not replace a newer mutation's refreshed catalog.
func (d *rpcDispatcher) storeCatalog(generation uint64, files []gcodeFile) {
	next := &catalogSnapshot{generation: generation, files: files}
	for {
		previous := d.catalogCache.Load()
		if previous != nil && previous.generation > generation {
			return
		}
		if d.catalogCache.CompareAndSwap(previous, next) {
			return
		}
	}
}

func (d *rpcDispatcher) refreshedFilePage(ctx context.Context) ([]byte, [][]byte) {
	work := &rpcDispatcher{cfg: d.cfg, backend: d.backend, video: d.video, uploader: d.uploader}
	generation := d.catalogVersion.Load()
	reply, attributes := work.filePage(ctx, 0, filePageRich)
	d.storeCatalog(generation, work.tkCatalog)
	return reply, attributes
}
