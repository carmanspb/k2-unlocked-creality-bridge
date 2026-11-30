package main

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
	"github.com/gorilla/websocket"
)

const (
	lanStatusInterval = 3 * time.Second
	lanReadTimeout    = 45 * time.Second
)

type lanService struct {
	ctx     context.Context
	cfg     registration.Config
	backend *moonraker
	mu      sync.Mutex
	cloud   bool
	status  map[string]any
	sampled time.Time
	slots   openSlotCache
	chamber string
}

func startLAN(ctx context.Context, cfg registration.Config, backend *moonraker) (func(), error) {
	if cfg.LAN.Bind == "" {
		return func() {}, nil
	}
	serviceCtx, cancel := context.WithCancel(ctx)
	lan := &lanService{ctx: serviceCtx, cfg: cfg, backend: backend}
	httpListener, err := net.Listen("tcp4", net.JoinHostPort(cfg.LAN.Bind, strconv.Itoa(cfg.LAN.InfoPort())))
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
	backend.lan = lan
	wsServer := &http.Server{Handler: http.HandlerFunc(lan.websocket), ReadHeaderTimeout: 5 * time.Second}
	go wsServer.Serve(ws)
	go httpServer.Serve(httpListener)
	return func() {
		stop()
		wsServer.Close()
		ws.Close()
	}, nil
}

func (l *lanService) identity() map[string]any {
	return map[string]any{
		"model": l.cfg.ModelCode(), "mac": strings.ToUpper(l.cfg.Printer.MAC),
		"hostname": "K2 Unlocked", "modelVersion": l.cfg.Printer.FirmwareVersion,
	}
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
	media := l.backend.serveMedia("")
	for _, prefix := range []string{"/downloads/humbnail/", "/downloads/thumbnail/"} {
		mux.HandleFunc(prefix, func(w http.ResponseWriter, r *http.Request) {
			if name, ok := strings.CutPrefix(r.URL.Path, prefix+"lan/"); ok {
				if !relativeFile(name) || !strings.HasSuffix(strings.ToLower(name), ".gcode.png") {
					http.NotFound(w, r)
					return
				}
				thumb := l.backend.thumbnailPath(r.Context(), strings.TrimSuffix(name, ".png"))
				if thumb == "" {
					http.NotFound(w, r)
					return
				}
				r.URL.Path = prefix + thumb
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
	file, err := os.CreateTemp("", "creality-lan-gcode-*")
	if err != nil {
		http.Error(w, "Upload storage unavailable", http.StatusServiceUnavailable)
		return
	}
	defer os.Remove(file.Name())
	defer file.Close()
	size, err := io.Copy(file, io.LimitReader(part, maxLANUpload+1))
	if size > maxLANUpload {
		http.Error(w, "G-code exceeds upload limit", http.StatusRequestEntityTooLarge)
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
		http.Error(w, "Moonraker did not accept the upload", http.StatusBadGateway)
		return
	}
	_, _ = io.WriteString(w, "OK")
}

type lanRequest struct {
	Method string
	Params map[string]json.RawMessage
}

func (l *lanService) websocket(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	// Native Creality Print proxies this connection without a browser Origin.
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "" }}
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
		defer cancel()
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
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	statusConsumer := false
	for {
		select {
		case <-ctx.Done():
			return
		case req := <-requests:
			if req.Method == "get" && string(req.Params["reqGcodeFile"]) == "1" {
				statusConsumer = true
				if write(l.sample(ctx)) != nil {
					return
				}
			}
			reply := l.request(ctx, req)
			if reply != nil && write(reply) != nil {
				return
			}
		case <-ping.C:
			if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(3*time.Second)) != nil {
				return
			}
		case <-ticker.C:
			if statusConsumer && write(l.sample(ctx)) != nil {
				return
			}
		}
	}
}

func (l *lanService) request(ctx context.Context, req lanRequest) map[string]any {
	failure := func(code int, message string) map[string]any {
		return map[string]any{"err": map[string]any{"errcode": code, "key": 0, "value": message}}
	}
	switch req.Method {
	case "get":
		reply := make(map[string]any)
		if string(req.Params["reqGcodeFile"]) == "1" || string(req.Params["reqGcodeList"]) == "1" {
			files, err := l.listFiles(ctx)
			if err != nil {
				return failure(503, "Moonraker file listing unavailable")
			}
			reply["retGcodeFileInfo2"] = files
		}
		if string(req.Params["boxsInfo"]) == "1" {
			status := l.sample(ctx)
			if status["connect"] != 1 {
				return failure(503, "Moonraker CFS inventory unavailable")
			}
			reply["boxsInfo"] = status["boxsInfo"]
		}
		if len(reply) != 0 {
			return reply
		}
		return nil
	case "set":
		if l.cfg.LAN.ReadOnly {
			return failure(403, "LAN printer controls are disabled")
		}
		var err error
		switch {
		case len(req.Params) == 1 && string(req.Params["pause"]) == "1":
			err = l.backend.printAction(ctx, "pause")
		case len(req.Params) == 1 && string(req.Params["pause"]) == "0":
			err = l.backend.printAction(ctx, "resume")
		case len(req.Params) == 1 && string(req.Params["stop"]) == "1":
			err = l.backend.printAction(ctx, "cancel")
		case len(req.Params) == 1 || (len(req.Params) == 2 && string(req.Params["enableSelfTest"]) == "0"):
			if len(req.Params) == 1 && req.Params["opGcodeFile"] == nil {
				return failure(400, "Unsupported LAN command")
			}
			file, valid := localFile(req.Params["opGcodeFile"], "printprt:")
			if !valid {
				var command string
				_ = json.Unmarshal(req.Params["opGcodeFile"], &command)
				file, valid = strings.CutPrefix(command, "printprt:/usr/data/printer_data/gcodes/")
			}
			if !valid || !relativeFile(file) || !strings.EqualFold(path.Ext(file), ".gcode") {
				return failure(400, "Unsupported LAN command or invalid print path")
			}
			err = l.backend.startPrint(ctx, file, nil)
		default:
			return failure(400, "Unsupported LAN command or print option")
		}
		if err != nil {
			return failure(503, "Moonraker did not accept the print command")
		}
		l.mu.Lock()
		l.sampled = time.Time{}
		l.mu.Unlock()
		return nil
	default:
		return failure(400, "Unsupported LAN request")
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
				"thumbnail": "/downloads/thumbnail/lan/" + f.Path + ".png",
			})
		}
	}
	return reply, nil
}

func (l *lanService) sample(ctx context.Context) map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.cloud && time.Since(l.sampled) >= lanStatusInterval {
		controls := l.cfg.Printer.Controls
		controls.BackendProfile = l.cfg.Printer.BackendProfile
		profile := selectedBackend(controls)
		controls.PeripheralProfile = profile.CommandsProfile
		controls.NativeCFS = controls.BackendProfile == "" || controls.BackendProfile == "k2-unlocked"
		chamber := l.cfg.ChamberHeater
		if chamber == "" && (l.status == nil || l.status["connect"] == 0) {
			chamber = configuredChamber(configuredBackendLimits(ctx, l.backend), profile.Heaters["chamber"])
		} else if chamber == "" {
			chamber = l.chamber
		}
		attrs, telemetry, err := snapshotWithOpenSlots(ctx, l.backend, chamber, controls, &l.slots)
		l.recordStatus(chamber, attrs, telemetry, err)
	}
	if l.status == nil {
		return unavailableLANStatus()
	}
	return l.status
}

// Caller holds mu. Build a new immutable frame so concurrent viewers can encode
// it after releasing the lock.
func (l *lanService) recordStatus(chamber string, attrs map[string]any, telemetry map[string]int, err error) {
	l.status = lanStatus(attrs, telemetry, err)
	l.sampled = time.Now()
	l.chamber = chamber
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
	frame := map[string]any{
		"connect": 1, "state": state, "deviceState": deviceState, "printFileName": attrs["print"],
		"printProgress": telemetry["printProgress"], "printJobTime": telemetry["printJobTime"],
		"printLeftTime": telemetry["_lanRemaining"], "layer": 0, "TotalLayer": telemetry["_lanTotalLayer"],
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
	for _, key := range []string{"cfsConnect", "modelFanPct", "caseFanPct", "auxiliaryFanPct", "fan"} {
		if value, ok := attrs[key]; ok {
			frame[key] = value
		}
	}
	boxes, _ := attrs["boxsInfo"].(map[string]any)
	boxInfo := map[string]any{"materialBoxs": []any{}, "same_material": []any{}, "color_same_material": []any{}}
	maps.Copy(boxInfo, boxes)
	frame["boxsInfo"] = boxInfo
	if value, ok := attrs["led_state"]; ok {
		frame["lightSw"] = value
	}
	return frame
}
