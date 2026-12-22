package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

type lanCameraDescription struct {
	Type string `json:"type"`
	SDP  string `json:"sdp"`
}

type lanCamera struct {
	ctx     context.Context
	origin  string
	viewers chan struct{}
}

func (l *lanService) startCamera() (func(), error) {
	if !l.cfg.LAN.Camera {
		return startCameraViewerLease(l.ctx, l.cfg, "print"), nil
	}
	origin := l.cfg.Printer.CameraBaseURL
	if origin == "" {
		origin = serviceOrigin(l.cfg.LAN.Bind, l.cfg.Printer.CameraPort)
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort(l.cfg.LAN.Bind, "8000"))
	if err != nil {
		return nil, err
	}
	camera := &lanCamera{ctx: l.ctx, origin: origin, viewers: make(chan struct{}, 4)}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /call/webrtc_local", camera.call)
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 14 * time.Second}
	go server.Serve(listener)
	stopLease := startCameraViewerLease(l.ctx, l.cfg, "print")
	return func() {
		stopLease()
		server.Close()
		listener.Close()
	}, nil
}

func (c *lanCamera) call(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != "" {
		http.Error(w, "Browser-origin signaling is unavailable", http.StatusForbidden)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(base64.StdEncoding.EncodedLen(maxSignalFrame))))
	if err != nil {
		http.Error(w, "Could not read camera offer", http.StatusBadRequest)
		return
	}
	payload, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	var offer lanCameraDescription
	if err != nil || json.Unmarshal(payload, &offer) != nil || offer.Type != "offer" || !strings.HasPrefix(offer.SDP, "v=0\r\n") {
		http.Error(w, "Invalid camera offer", http.StatusBadRequest)
		return
	}
	select {
	case c.viewers <- struct{}{}:
	default:
		http.Error(w, "LAN camera is busy", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 11*time.Second)
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()
	endpoint, capabilities, err := cameraSignalEndpoint(ctx, c.origin)
	if err != nil {
		<-c.viewers
		http.Error(w, "Camera service unavailable", http.StatusBadGateway)
		return
	}
	if capabilities.BridgeViewerPort != 0 {
		endpoint = cameraViewerEndpoint(capabilities.BridgeViewerPort, "/api/print/ws?src=chamber")
	}
	dialer := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
	peer, answer, err := cameraAnswer(ctx, &dialer, endpoint, offer.SDP)
	if err != nil {
		<-c.viewers
		http.Error(w, "Camera did not answer", http.StatusBadGateway)
		return
	}
	body, _ := json.Marshal(lanCameraDescription{Type: "answer", SDP: answer})
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if _, err := io.WriteString(w, base64.StdEncoding.EncodeToString(body)); err != nil {
		peer.Close()
		<-c.viewers
		return
	}
	go c.retainPeer(peer)
}

func (c *lanCamera) retainPeer(peer *websocket.Conn) {
	defer func() {
		peer.Close()
		<-c.viewers
	}()
	stop := context.AfterFunc(c.ctx, func() { peer.Close() })
	defer stop()
	for {
		if _, _, err := peer.ReadMessage(); err != nil {
			return
		}
	}
}
