package main

import (
	"context"
	"time"

	"github.com/gorilla/websocket"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

// Keep the Camera's extra slot tied to the lifetime of the relevant Bridge
// service, independently of any particular viewer or cloud signaling socket.
func startCameraViewerLease(ctx context.Context, cfg registration.Config, mode string) func() {
	if cfg.Printer.CameraBaseURL == "" && cfg.Printer.CameraPort == 0 {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		dialer := websocket.Dialer{HandshakeTimeout: 2 * time.Second}
		for ctx.Err() == nil {
			var origin string
			var err error
			if mode == "print" && cfg.Printer.CameraBaseURL == "" {
				origin = serviceOrigin(cfg.LAN.Bind, cfg.Printer.CameraPort)
			} else {
				origin, err = configuredCameraOrigin(ctx, cfg)
			}
			if err == nil {
				_, capabilities, err := cameraSignalEndpoint(ctx, origin)
				if err == nil && capabilities.BridgeViewerPort != 0 {
					holdCameraViewerLease(ctx, &dialer, capabilities.BridgeViewerPort, mode)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func holdCameraViewerLease(ctx context.Context, dialer *websocket.Dialer, port int, mode string) {
	connection, response, err := dialer.DialContext(ctx, cameraViewerEndpoint(port, "/api/bridge/"+mode), nil)
	if err != nil {
		if response != nil {
			response.Body.Close()
		}
		return
	}
	defer connection.Close()
	stop := context.AfterFunc(ctx, func() { connection.Close() })
	defer stop()
	connection.SetReadLimit(1024)
	for ctx.Err() == nil {
		if _, _, err := connection.ReadMessage(); err != nil {
			return
		}
	}
}
