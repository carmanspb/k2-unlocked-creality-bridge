package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
	"github.com/gorilla/websocket"
)

const lanReadTimeout = 45 * time.Second

type lanService struct {
	ctx            context.Context
	cfg            registration.Config
	backend        *moonraker
	mu             sync.Mutex
	cloud          bool
	cloudRefresh   chan struct{}
	status         map[string]any
	sampled        time.Time
	revision       uint64
	updates        chan struct{}
	refreshPending bool
	fastUntil      time.Time
	limits         map[string]backendLimits
	covers         map[string]lanTimelapseCover
}

func startLAN(ctx context.Context, cfg registration.Config, backend *moonraker) (func(), error) {
	if cfg.LAN.Bind == "" {
		return func() {}, nil
	}
	if cfg.LAN.Bind == registration.AutoBind {
		return watchPrinterLAN(ctx, cfg, backend)
	}
	return startLANAt(ctx, cfg, backend, cfg.LAN.Bind)
}

func startLANAt(ctx context.Context, cfg registration.Config, backend *moonraker, httpBind string) (func(), error) {
	serviceCtx, cancel := context.WithCancel(ctx)
	lan := &lanService{ctx: serviceCtx, cfg: cfg, backend: backend}
	httpListener, err := net.Listen("tcp4", net.JoinHostPort(httpBind, strconv.Itoa(cfg.LAN.InfoPort())))
	if err != nil {
		cancel()
		return nil, err
	}
	discovery, err := lan.startDiscovery()
	if err != nil {
		cancel()
		httpListener.Close()
		return nil, err
	}
	httpServer := &http.Server{Handler: lan.httpHandler(), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	stop := func() {
		cancel()
		discovery()
		httpServer.Close()
		httpListener.Close()
	}
	if cfg.LAN.DiscoveryOnly {
		go httpServer.Serve(httpListener)
		return stop, nil
	}
	ws, err := net.Listen("tcp4", net.JoinHostPort(cfg.LAN.Bind, "9999"))
	if err != nil {
		stop()
		return nil, err
	}
	stopCamera, err := lan.startCamera()
	if err != nil {
		ws.Close()
		stop()
		return nil, err
	}
	backend.lan.Store(lan)
	wsServer := &http.Server{Handler: http.HandlerFunc(lan.websocket), ReadHeaderTimeout: 5 * time.Second}
	go wsServer.Serve(ws)
	go httpServer.Serve(httpListener)
	return func() {
		stop()
		backend.lan.CompareAndSwap(lan, nil)
		stopCamera()
		wsServer.Close()
		ws.Close()
	}, nil
}

func (l *lanService) identity() map[string]any {
	info := map[string]any{
		"model": l.cfg.ModelCode(), "mac": strings.ToUpper(l.cfg.Printer.MAC),
		"hostname": "K2 Unlocked", "modelVersion": l.cfg.Printer.FirmwareVersion,
		"video": 0,
	}
	if l.cfg.LAN.Camera {
		// Creality Print's LAN submission dialog checks video before
		// selecting the WebRTC transport advertised by webrtcSupport.
		info["video"] = 1
		info["webrtcSupport"] = 1
	}
	return info
}

func (l *lanService) httpHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /info", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(l.identity())
	})
	if l.cfg.LAN.DiscoveryOnly {
		return mux
	}
	if !l.cfg.LAN.ReadOnly {
		mux.HandleFunc("POST /upload/{name}", l.upload)
	}
	media := l.backend.serveMedia(l.cfg.Printer.TimelapseRoot)
	for _, prefix := range []string{"/downloads/humbnail/", "/downloads/thumbnail/"} {
		mux.HandleFunc(prefix, func(w http.ResponseWriter, r *http.Request) {
			if encoded, ok := strings.CutPrefix(r.URL.Path, prefix+"lan-"); ok {
				raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSuffix(encoded, ".png"))
				name := string(raw)
				if err != nil || !relativeFile(name) || !strings.EqualFold(path.Ext(name), ".gcode") {
					http.NotFound(w, r)
					return
				}
				thumb := l.backend.thumbnailPath(r.Context(), name)
				if thumb == "" {
					http.NotFound(w, r)
					return
				}
				r.URL.Path = prefix + thumb
			} else if coverPath := l.timelapseCover(r.Context(), strings.TrimPrefix(r.URL.Path, prefix)); coverPath != "" {
				r.URL.Path = coverPath
			} else if name, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, prefix), ".png"); ok && relativeFile(name) {
				if thumb := l.backend.thumbnailPath(r.Context(), name+".gcode"); thumb != "" {
					r.URL.Path = "/gcodes/" + thumb
				}
			}
			media.ServeHTTP(w, r)
		})
	}
	mux.HandleFunc("GET /downloads/original/current_print_image.png", func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		file, _ := l.status["printFileName"].(string)
		l.mu.Unlock()
		thumb := l.backend.thumbnailPath(r.Context(), file)
		if thumb == "" {
			http.NotFound(w, r)
			return
		}
		r.URL.Path = "/downloads/thumbnail/" + thumb
		media.ServeHTTP(w, r)
	})
	return mux
}

const maxLANUpload = 512 * 1024 * 1024

func (l *lanService) upload(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != "" {
		http.Error(w, "Browser-origin uploads are unavailable", http.StatusForbidden)
		return
	}
	name := r.PathValue("name")
	if !relativeFile(name) || path.Base(name) != name || !strings.EqualFold(path.Ext(name), ".gcode") {
		http.Error(w, "Invalid G-code filename", http.StatusBadRequest)
		return
	}
	if !l.backend.lanUploadActive.CompareAndSwap(false, true) {
		http.Error(w, "Another LAN upload is in progress", http.StatusServiceUnavailable)
		return
	}
	defer l.backend.lanUploadActive.Store(false)
	deadline := time.Now().Add(5 * time.Minute)
	_ = http.NewResponseController(w).SetReadDeadline(deadline)
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	r.Body = http.MaxBytesReader(w, r.Body, maxLANUpload+64*1024)
	multipart, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "Expected multipart G-code upload", http.StatusBadRequest)
		return
	}
	part, err := multipart.NextPart()
	if err != nil || part.FormName() != "file" || part.FileName() != name {
		http.Error(w, "Expected a matching file part", http.StatusBadRequest)
		return
	}
	reservation := int64(maxLANUpload)
	if r.ContentLength > 0 {
		reservation = min(reservation, r.ContentLength)
	}
	release, err := l.backend.storage.reserve(l.cfg.LAN.UploadDir, reservation)
	if err != nil {
		http.Error(w, "Upload storage is busy or full", http.StatusServiceUnavailable)
		return
	}
	defer release()
	file, err := l.backend.storage.create(l.cfg.LAN.UploadDir, "creality-lan-gcode-")
	if err != nil {
		http.Error(w, "Upload storage unavailable", http.StatusServiceUnavailable)
		return
	}
	defer l.backend.storage.remove(l.cfg.LAN.UploadDir, file)
	defer file.Close()
	size, err := io.Copy(file, io.LimitReader(part, maxLANUpload+1))
	if size > maxLANUpload {
		http.Error(w, "G-code exceeds upload limit", http.StatusRequestEntityTooLarge)
		return
	}
	var storageErr *os.PathError
	if errors.As(err, &storageErr) {
		http.Error(w, "Unable to write G-code to upload storage", http.StatusServiceUnavailable)
		return
	}
	if err != nil || size == 0 {
		http.Error(w, "Incomplete G-code upload", http.StatusBadRequest)
		return
	}
	if _, err := multipart.NextPart(); err != io.EOF {
		http.Error(w, "Expected exactly one file part", http.StatusBadRequest)
		return
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		http.Error(w, "Upload storage unavailable", http.StatusServiceUnavailable)
		return
	}
	if err := l.backend.uploadGcode(ctx, name, file, size); err != nil {
		if errors.Is(err, errUploadFileInUse) {
			http.Error(w, "File is currently in use. Finish or cancel the print, or upload under a different filename.", http.StatusConflict)
			return
		}
		http.Error(w, "Moonraker did not accept the upload", http.StatusBadGateway)
		return
	}
	// Creality Print checks for OK, then parses the same body as JSON.
	// Other LAN clients may require the original two-byte response.
	if strings.HasPrefix(r.UserAgent(), "CrealityPrint/") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":0,"message":"OK"}`)
		return
	}
	_, _ = io.WriteString(w, "OK")
}

type lanRequest struct {
	Method string
	Params map[string]json.RawMessage
}

// Creality Print's embedded submission window sends a literal null origin.
// The product token distinguishes it from ordinary sandboxed browser pages.
// This is a compatibility check, not authentication. LAN access requires a trusted network.
var crealitySlicerAgent = regexp.MustCompile(`^Creality-Slicer/v[0-9]+(\.[0-9]+){2,3}( |$)`)

func allowLANWebSocketOrigin(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	return len(origins) == 1 && origins[0] == "null" &&
		len(r.Header.Values("User-Agent")) == 1 && crealitySlicerAgent.MatchString(r.UserAgent())
}

func (l *lanService) websocket(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	upgrader := websocket.Upgrader{CheckOrigin: allowLANWebSocketOrigin}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	ctx, cancel := context.WithCancel(l.ctx)
	defer cancel()
	conn.SetReadLimit(64 * 1024)
	_ = conn.SetReadDeadline(time.Now().Add(lanReadTimeout))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(lanReadTimeout))
	})
	requests := make(chan lanRequest)
	go func() {
		defer close(requests)
		for {
			var req lanRequest
			if err := conn.ReadJSON(&req); err != nil {
				return
			}
			select {
			case requests <- req:
			case <-ctx.Done():
				return
			}
		}
	}()
	write := func(reply any) error {
		_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
		return conn.WriteJSON(reply)
	}
	if write(l.identity()) != nil {
		return
	}
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	var poll <-chan time.Time
	var ticker *time.Ticker
	defer func() {
		if ticker != nil {
			ticker.Stop()
		}
	}()
	var updates <-chan struct{}
	var revision uint64
	actionRequests := make(chan lanAction, 8)
	actionDone := make(chan struct{})
	readRequests := make(chan lanRequest, 8)
	readReplies := make(chan map[string]any, 1)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			select {
			case <-ctx.Done():
				return
			case req := <-readRequests:
				reply := l.request(ctx, req, &lanPrintMatch{})
				if reply != nil {
					select {
					case readReplies <- reply:
					case <-ctx.Done():
						return
					}
				}
			}
		}
	}()
	go l.runActions(ctx, actionRequests, readReplies, actionDone)
	defer func() { cancel(); <-readDone; <-actionDone }()
	sendStatus := func(force bool) error {
		status, nextRevision, nextUpdates := l.sampleAndWatch(ctx)
		updates = nextUpdates
		if ticker == nil {
			ticker = time.NewTicker(time.Second)
			poll = ticker.C
		}
		if !force && nextRevision == revision {
			return nil
		}
		revision = nextRevision
		return write(status)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case req, ok := <-requests:
			if !ok {
				close(actionRequests)
				for {
					select {
					case <-actionDone:
						return
					case <-readReplies:
					case <-ctx.Done():
						return
					}
				}
			}
			if req.Method == "get" && string(req.Params["reqGcodeFile"]) == "1" {
				if sendStatus(true) != nil {
					return
				}
			}
			if req.Method == "get" {
				select {
				case readRequests <- req:
				default:
					if write(lanFailure(503, "LAN read queue is busy")) != nil {
						return
					}
				}
				continue
			}
			phase := 0
			if req.Method == "set" && len(req.Params) == 1 && req.Params["feedInOrOut"] != nil {
				phase, _ = lanFilamentCommand(req.Params["feedInOrOut"])
			}
			if lanAsyncAction(req) {
				lease, ok := l.backend.newAction(ctx)
				if !ok {
					if write(lanFailure(503, "LAN action queue is busy")) != nil {
						return
					}
					continue
				}
				select {
				case actionRequests <- lanAction{lease: lease, request: req}:
				default:
					lease.release()
					if write(lanFailure(503, "LAN action queue is busy")) != nil {
						return
					}
				}
				continue
			}
			if phase != 0 && write(map[string]any{"feedState": phase}) != nil {
				return
			}
			reply := l.request(ctx, req, &lanPrintMatch{})
			if phase != 0 && reply["err"] != nil {
				reply["feedState"] = l.filamentReadback()
			}
			if reply != nil && write(reply) != nil {
				return
			}
		case reply := <-readReplies:
			if write(reply) != nil {
				return
			}
		case <-ping.C:
			if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(3*time.Second)) != nil {
				return
			}
		case <-updates:
			if sendStatus(false) != nil {
				return
			}
		case <-poll:
			if sendStatus(false) != nil {
				return
			}
		}
	}
}

func lanFailure(code int, message string) map[string]any {
	return map[string]any{"err": map[string]any{"errcode": code, "key": 0, "value": message}}
}

func (l *lanService) request(ctx context.Context, req lanRequest, printMatch *lanPrintMatch) map[string]any {
	switch req.Method {
	case "get":
		reply := make(map[string]any)
		if string(req.Params["spaceInfo"]) == "1" {
			size, err := l.backend.storage.usableMiB(l.cfg.LAN.UploadDir, maxLANUpload)
			if err != nil {
				return lanFailure(503, "Upload storage unavailable")
			}
			reply["spaceInfo"] = map[string]any{"canUseSize": size}
		}
		if string(req.Params["reqGcodeFile"]) == "1" || string(req.Params["reqGcodeList"]) == "1" {
			files, err := l.listFiles(ctx)
			if err != nil {
				return lanFailure(503, "Moonraker file listing unavailable")
			}
			reply["retGcodeFileInfo2"] = files
		}
		if string(req.Params["reqHistory"]) == "1" {
			records, err := l.history(ctx)
			if err != nil {
				return lanFailure(503, "Moonraker print history unavailable")
			}
			reply["historyList"] = records
		}
		if string(req.Params["reqElapseVideoList"]) == "1" {
			clips, ok := l.listTimelapses(ctx)
			if !ok {
				return lanFailure(503, "Moonraker timelapse listing unavailable")
			}
			reply["elapseVideoList"] = clips
		}
		if string(req.Params["boxsInfo"]) == "1" || string(req.Params["boxConfig"]) == "1" {
			status := l.sample(ctx)
			for _, key := range []string{"boxsInfo", "boxConfig"} {
				if value, ok := status[key]; ok && string(req.Params[key]) == "1" {
					reply[key] = value
				}
			}
		}
		if len(reply) != 0 {
			return reply
		}
		return nil
	case "set":
		if l.cfg.LAN.ReadOnly {
			if len(req.Params) == 1 && req.Params["refreshBox"] != nil {
				return rfidLANReply(-1, "LAN printer controls are disabled")
			}
			return lanFailure(403, "LAN printer controls are disabled")
		}
		if len(req.Params) == 1 {
			for key, raw := range req.Params {
				switch key {
				case "ctrlVideoFiles":
					return l.removeTimelapse(ctx, raw)
				case "deleteHistory":
					return l.removeHistory(ctx, raw)
				case "feedInOrOut":
					return l.startFilament(ctx, raw)
				case "refreshBox":
					return l.startRFIDRefresh(ctx, raw)
				case "opGcodeFile":
					var command string
					if json.Unmarshal(raw, &command) == nil {
						if filename, deleteFile := strings.CutPrefix(command, "deleteprt:"); deleteFile {
							return l.removeLocalFile(ctx, filename)
						}
					}
				case "autohome", "setPosition":
					return l.motionReply(ctx, key, raw)
				case "pause", "stop", "colorMatch", "multiColorPrint":
				default:
					if l.control(ctx, key, raw) {
						l.requestStatusRefresh(false)
						return nil
					}
					return lanFailure(400, "LAN control rejected or unsupported by this backend")
				}
			}
		}
		var err error
		switch {
		case len(req.Params) == 1 && string(req.Params["pause"]) == "1":
			err = l.backend.printAction(ctx, "pause")
		case len(req.Params) == 1 && string(req.Params["pause"]) == "0":
			err = l.backend.printAction(ctx, "resume")
		case len(req.Params) == 1 && string(req.Params["stop"]) == "1":
			err = l.backend.printAction(ctx, "cancel")
		case len(req.Params) == 1 && req.Params["colorMatch"] != nil:
			match, ok := decodeLANPrintMatch(req.Params["colorMatch"])
			*printMatch = match
			if !ok {
				return lanFailure(400, "Invalid CFS tool-to-slot assignment")
			}
			return nil
		case len(req.Params) == 1 && req.Params["multiColorPrint"] != nil:
			match := *printMatch
			*printMatch = lanPrintMatch{}
			calibrate, ok := match.startCalibration(req.Params["multiColorPrint"])
			if !ok {
				return lanFailure(400, "Multicolor print requires matching CFS assignments and a valid calibration option")
			}
			err = l.backend.startMappedPrint(ctx, match.file, match.assignments, true, calibrate)
		case len(req.Params) == 1 || (len(req.Params) == 2 &&
			(string(req.Params["enableSelfTest"]) == "0" || string(req.Params["enableSelfTest"]) == "1")):
			if len(req.Params) == 1 && req.Params["opGcodeFile"] == nil {
				return lanFailure(400, "Unsupported LAN command")
			}
			var command string
			_ = json.Unmarshal(req.Params["opGcodeFile"], &command)
			filename, valid := strings.CutPrefix(command, "printprt:")
			file := lanPrintFile(filename)
			if !valid || file == "" {
				return lanFailure(400, "Unsupported LAN command or invalid print path")
			}
			*printMatch = lanPrintMatch{}
			err = l.backend.startUnmappedPrint(ctx, file, string(req.Params["enableSelfTest"]) == "1")
		default:
			return lanFailure(400, "Unsupported LAN command or print option")
		}
		if err != nil {
			if errors.Is(err, errActionUncertain) {
				return lanFailure(504, "Command result unknown; check printer state before retrying")
			}
			return lanFailure(503, "Moonraker did not accept the print command")
		}
		l.requestStatusRefresh(false)
		return nil
	default:
		return lanFailure(400, "Unsupported LAN request")
	}
}

func (l *lanService) requestStatusRefresh(filament bool) {
	l.mu.Lock()
	l.refreshPending = true
	if filament {
		l.fastUntil = time.Now().Add(15 * time.Second)
	}
	l.signalStatusLocked()
	refresh := l.cloudRefresh
	l.mu.Unlock()
	select {
	case refresh <- struct{}{}:
	default:
	}
}

func (l *lanService) listFiles(ctx context.Context) ([]map[string]any, error) {
	var files []gcodeFile
	if err := l.backend.fileQuery(ctx, "/server/files/list", url.Values{"root": {"gcodes"}}, &files); err != nil {
		return nil, err
	}
	reply := make([]map[string]any, 0, len(files))
	for _, f := range files {
		if relativeFile(f.Path) && strings.EqualFold(path.Ext(f.Path), ".gcode") {
			reply = append(reply, map[string]any{
				"name": path.Base(f.Path), "path": gcodeRoot + f.Path, "file_size": f.Size,
				"create_time": int64(f.Modified), "custom_types": 1,
				"thumbnail": "/downloads/thumbnail/lan-" + base64.RawURLEncoding.EncodeToString([]byte(f.Path)) + ".png",
			})
		}
	}
	return reply, nil
}

func (l *lanService) removeLocalFile(ctx context.Context, filename string) map[string]any {
	name := lanPrintFile(filename)
	if name == "" {
		return lanFailure(400, "Invalid LAN G-code path")
	}
	if !l.backend.canDeleteGcodes(ctx, []string{name}) {
		return lanFailure(403, "G-code is unavailable, read-only, or in use")
	}
	if !l.backend.deleteFile(ctx, "gcodes", name) {
		return lanFailure(503, "Moonraker did not accept the G-code removal")
	}
	files, err := l.listFiles(ctx)
	if err != nil {
		return lanFailure(503, "G-code removed but Moonraker's updated list is unavailable")
	}
	return map[string]any{"retGcodeFileInfo2": files}
}

type lanTimelapseCover struct {
	path     string
	gcode    string
	modified float64
}

func (l *lanService) timelapseCover(ctx context.Context, alias string) string {
	l.mu.Lock()
	cover := l.covers[alias]
	l.mu.Unlock()
	if cover.path != "" {
		return cover.path
	}
	if cover.gcode != "" {
		if thumb := l.backend.thumbnailPath(ctx, cover.gcode); thumb != "" {
			return "/gcodes/" + thumb
		}
	}
	return ""
}

func (l *lanService) listTimelapses(ctx context.Context) ([]map[string]any, bool) {
	reply := make([]map[string]any, 0)
	root := l.cfg.Printer.TimelapseRoot
	if root == "" {
		return reply, true
	}
	files, ok := (&rpcDispatcher{cfg: l.cfg, backend: l.backend}).timelapseFiles(ctx)
	if !ok {
		return nil, false
	}
	covers := make(map[string]lanTimelapseCover, len(files))
	for _, file := range files {
		name := file.Gcode
		if !relativeFile(name) {
			name = strings.TrimSuffix(file.Path, path.Ext(file.Path))
		}
		start := int64(file.Modified)
		for _, layout := range []string{time.RFC3339, "2006-01-02_15-04-05"} {
			if timestamp, err := time.Parse(layout, file.Start); err == nil {
				start = timestamp.Unix()
				break
			}
		}
		duration := float64(0)
		if file.Duration != nil && *file.Duration > 0 {
			duration = *file.Duration
		}
		// Creality Print derives the image URL by replacing the G-code
		// suffix of the displayed job name with .png.
		stem := name
		if gcode, _, found := strings.Cut(name, ".gcode"); found {
			stem = gcode
		}
		alias := stem + ".png"
		cover := lanTimelapseCover{modified: file.Modified}
		switch {
		case file.cover != "":
			cover.path = "/" + root + "/" + file.cover
		case relativeFile(file.HistoryThumbnail) && strings.HasPrefix(file.HistoryThumbnail, "gcodes/"):
			cover.path = "/" + file.HistoryThumbnail
		case relativeFile(file.Gcode):
			cover.gcode = file.Gcode
		}
		if previous, exists := covers[alias]; !exists || cover.modified > previous.modified {
			covers[alias] = cover
		}
		reply = append(reply, map[string]any{
			"id": mediaRecordID(root, file.gcodeFile), "video": file.Path,
			"videoname": path.Base(file.Path), "size": file.Size,
			"name": gcodeRoot + name, "starttime": start, "duration": duration,
		})
	}
	l.mu.Lock()
	l.covers = covers
	l.mu.Unlock()
	return reply, true
}

func (l *lanService) removeTimelapse(ctx context.Context, raw json.RawMessage) map[string]any {
	root := l.cfg.Printer.TimelapseRoot
	fields, valid := rpcObject(json.NewDecoder(bytes.NewReader(raw)))
	var file string
	if !valid || len(fields) != 3 || string(fields["cmd"]) != `"remove"` || string(fields["printId"]) != `""` ||
		json.Unmarshal(fields["file"], &file) != nil || !relativeFile(file) || !strings.EqualFold(path.Ext(file), ".mp4") {
		return lanFailure(400, "Invalid LAN timelapse removal request")
	}
	if root == "" {
		return lanFailure(404, "Timelapse storage is unavailable")
	}
	l.backend.timelapseMu.Lock()
	defer l.backend.timelapseMu.Unlock()
	files, ok := (&rpcDispatcher{cfg: l.cfg, backend: l.backend}).timelapseFiles(ctx)
	if !ok {
		return lanFailure(503, "Moonraker timelapse listing unavailable")
	}
	for _, clip := range files {
		if clip.Path != file {
			continue
		}
		if !strings.Contains(clip.Permissions, "w") {
			return lanFailure(403, "Timelapse is read-only")
		}
		uploader := l.backend.timelapseUploader
		localID := mediaRecordID(root, clip.gcodeFile)
		if uploader != nil && uploader.uploading(localID) {
			return lanFailure(409, "Timelapse is uploading to Creality Cloud")
		}
		if !l.backend.deleteFile(ctx, root, clip.Path) {
			return lanFailure(503, "Moonraker did not accept the timelapse removal")
		}
		if uploader != nil {
			uploader.forget(localID)
		}
		// Creality Print clears the selection immediately and updates the
		// visible rows from elapseVideoList, including an empty list.
		clips, ok := l.listTimelapses(ctx)
		if !ok {
			return lanFailure(503, "Timelapse removed but Moonraker's updated list is unavailable")
		}
		return map[string]any{"elapseVideoList": clips}
	}
	return lanFailure(404, "Timelapse is no longer listed")
}

func (l *lanService) signalStatusLocked() {
	if l.updates != nil {
		close(l.updates)
	}
	l.updates = make(chan struct{})
}

func (l *lanService) statusInterval(base time.Duration) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if time.Now().Before(l.fastUntil) {
		return min(base, time.Second)
	}
	return base
}

func (l *lanService) sample(ctx context.Context) map[string]any {
	status, _, _ := l.sampleAndWatch(ctx)
	return status
}

func (l *lanService) sampleAndWatch(ctx context.Context) (map[string]any, uint64, <-chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	interval := printerStatusInterval
	if l.refreshPending || time.Now().Before(l.fastUntil) || (l.backend != nil && l.backend.cfsReadback.active()) {
		interval = time.Second
	}
	if !l.cloud && time.Since(l.sampled) >= interval {
		controls := l.cfg.Printer.Controls
		controls.BackendProfile = l.cfg.Printer.BackendProfile
		profile := selectedBackend(controls)
		controls.PeripheralProfile = profile.CommandsProfile
		controls.NativeCFS = controls.BackendProfile == "" || controls.BackendProfile == "k2-unlocked"
		chamber := l.cfg.ChamberHeater
		if l.limits == nil || l.status["connect"] == 0 {
			l.limits = configuredBackendLimits(ctx, l.backend)
		}
		if chamber == "" {
			chamber = configuredChamber(l.limits, profile.Heaters["chamber"])
		}
		attrs, telemetry, err := snapshot(ctx, l.backend, chamber, controls)
		if err == nil {
			l.backend.reportCFSReadback(ctx, attrs)
		}
		l.recordStatus(chamber, attrs, telemetry, err)
	}
	if l.updates == nil {
		l.updates = make(chan struct{})
	}
	if l.status == nil {
		return unavailableLANStatus(), l.revision, l.updates
	}
	return l.status, l.revision, l.updates
}

// Caller holds mu. Build a new immutable frame so concurrent viewers can encode
// it after releasing the lock.
func (l *lanService) recordStatus(chamber string, attrs map[string]any, telemetry map[string]int, err error) {
	l.status = lanStatus(attrs, telemetry, err)
	if err == nil {
		profile := selectedBackend(l.cfg.Printer.Controls)
		for field, object := range map[string]string{
			"maxNozzleTemp": profile.Heaters["nozzle"], "maxBedTemp": profile.Heaters["bed"],
		} {
			if value := l.limits[object].MaxTemp; value >= 1 && value <= 1000 {
				l.status[field] = int(value)
			}
		}
		if maximum, ok := chamberTargetLimit(l.limits, chamber); ok && maximum > 0 {
			l.status["maxBoxTemp"] = maximum
		}
	}
	l.sampled = time.Now()
	l.refreshPending = false
	l.revision++
	l.signalStatusLocked()
}

func unavailableLANStatus() map[string]any {
	return map[string]any{"connect": 0, "deviceState": 10000, "state": 0, "printFileName": "", "printProgress": 0}
}

func lanStatus(attrs map[string]any, telemetry map[string]int, err error) map[string]any {
	if err != nil {
		return unavailableLANStatus()
	}
	state, _ := attrs["state"].(int)
	deviceState := 0
	if state == 1 || state == 5 {
		deviceState = 1
	}
	homed := telemetry["_lanHomedAxes"]
	frame := map[string]any{
		"feedState": 0,
		"autohome":  fmt.Sprintf("X:%d Y:%d Z:%d", homed&1, (homed>>1)&1, (homed>>2)&1),
		"connect":   1, "state": state, "deviceState": deviceState, "printFileName": attrs["print"],
		"printProgress": telemetry["printProgress"], "printJobTime": telemetry["printJobTime"],
		"printLeftTime": telemetry["_lanRemaining"], "layer": 0, "TotalLayer": telemetry["_lanTotalLayer"],
	}
	cfsError, _ := attrs["_cfsOperationError"].(string)
	if code, ok := attrs["_lanRFIDResult"].(int); ok {
		maps.Copy(frame, rfidLANReply(code, cfsError))
	} else if cfsError != "" {
		frame["err"] = lanFailure(409, cfsError)["err"]
	}
	if layer, ok := attrs["layer"]; ok {
		frame["layer"] = layer
	}
	for _, edge := range [][3]string{
		{"nozzleTemp", "nozzleTemp", "targetNozzleTemp"},
		{"bedTemp", "bedTemp0", "targetBedTemp0"},
		{"boxTemp", "boxTemp", "targetBoxTemp"},
	} {
		if current, ok := telemetry[edge[0]]; ok {
			frame[edge[1]], frame[edge[2]] = current, attrs[edge[0]+"2"]
		}
	}
	boxConfig := make(map[string]int)
	for _, key := range []string{"autoRefill", "cAutoFeed", "cSelfTest", "cAutoUpdateFilament", "ignoreColorAutoFeed"} {
		if value, ok := attrs[key].(int); ok && (value == 0 || value == 1) {
			boxConfig[key] = value
		}
	}
	if len(boxConfig) != 0 {
		frame["boxConfig"] = boxConfig
	}
	for _, key := range []string{"cfsConnect", "curPosition", "materialDetector1", "feedState", "feedStateProgress", "feedStateTemp2"} {
		if value, ok := attrs[key]; ok {
			frame[key] = value
		}
	}
	if value, ok := telemetry["curFeedratePct"]; ok {
		frame["curFeedratePct"] = value
	}
	for _, fan := range [][2]string{
		{"modelFanPct", "fan"},
		{"caseFanPct", "fanCase"},
		{"auxiliaryFanPct", "fanAuxiliary"},
	} {
		if percent, ok := attrs[fan[0]].(int); ok {
			frame[fan[0]] = percent
			frame[fan[1]] = 0
			if percent > 0 {
				frame[fan[1]] = 1
			}
		}
	}
	boxes, _ := attrs["boxsInfo"].(map[string]any)
	boxInfo := map[string]any{"materialBoxs": []any{}, "same_material": []any{}, "color_same_material": []any{}}
	maps.Copy(boxInfo, boxes)
	frame["boxsInfo"] = lanCFSDetails(boxInfo, attrs)
	if value, ok := attrs["led_state"]; ok {
		frame["lightSw"] = value
	}
	return frame
}

func lanCFSDetails(wire, attrs map[string]any) map[string]any {
	boxes, _ := wire["materialBoxs"].([]map[string]any)
	inventory, _ := attrs["cfsList"].([]map[string]any)
	report := make([]map[string]any, 0, len(boxes)+1)
	for index, box := range boxes {
		mapped := maps.Clone(box)
		materials, _ := box["materials"].([]map[string]any)
		var ports []map[string]any
		if index < len(inventory) {
			ports, _ = inventory[index]["portList"].([]map[string]any)
		}
		slots := make([]map[string]any, 0, len(materials))
		for index, material := range materials {
			slot := maps.Clone(material)
			var port map[string]any
			if index < len(ports) {
				port = ports[index]
			}
			addLANMaterialDetails(slot, port)
			slots = append(slots, slot)
		}
		mapped["materials"] = slots
		report = append(report, mapped)
	}
	if rack, _ := attrs["rackFilament"].(map[string]any); len(rack) != 0 {
		slot := map[string]any{"id": 0, "type": "", "color": "", "state": 1}
		if material, ok := rack["filamentType"].(string); ok {
			slot["type"] = material
		}
		if color, ok := rack["filamentsColor"].(string); ok {
			slot["color"] = color
		}
		addLANMaterialDetails(slot, rack)
		report = append(report, map[string]any{"id": 0, "state": 0, "type": 1, "materials": []map[string]any{slot}})
	}
	wire["materialBoxs"] = report
	return wire
}

func addLANMaterialDetails(slot, port map[string]any) {
	for target, source := range map[string]string{
		"name": "name", "vendor": "cBrandName", "minTemp": "nozzleTempMin", "maxTemp": "nozzleTempMax",
	} {
		if value, ok := port[source]; ok {
			slot[target] = value
		}
	}
	if selected, ok := port["selected"].(bool); ok {
		slot["selected"] = 0
		if selected {
			slot["selected"] = 1
		}
	}
	// The detailed panel reads color.length and uses percent as an SVG radius.
	for _, key := range []string{"color", "type", "name", "vendor", "rfid"} {
		if _, ok := slot[key].(string); !ok {
			slot[key] = ""
		}
	}
	// Stock uses a full-size swatch for a configured color without a
	// remaining amount. The remaining-filament feature is not advertised.
	if slot["percent"] == nil {
		slot["percent"] = 0
		if slot["color"] != "" {
			slot["percent"] = 100
		}
	}
	for _, key := range []string{"state", "selected", "editStatus"} {
		if slot[key] == nil {
			slot[key] = 0
		}
	}
}
