package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestLANCameraTranslatesOfferAndRetainsSession(t *testing.T) {
	const offer = "v=0\r\ns=synthetic offer\r\n"
	const answer = "v=0\r\ns=synthetic answer\r\n"
	closed := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/api/capabilities", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"version":1,"answerer":true,"signaling":"/api/ws","session_lifetime":"websocket"}`)
	})
	mux.HandleFunc("/api/ws", func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{}
		peer, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer peer.Close()
		defer close(closed)
		var message cameraMessage
		if err := peer.ReadJSON(&message); err != nil || message.Type != "webrtc/session" {
			t.Errorf("session request: %v", err)
			return
		}
		_ = peer.WriteJSON(map[string]any{"type": "webrtc/session", "value": map[string]int{"version": 1, "id": 1}})
		if err := peer.ReadJSON(&message); err != nil || message.Type != "webrtc/offer" || message.Value != offer {
			t.Errorf("offer request: %v", err)
			return
		}
		_ = peer.WriteJSON(cameraMessage{"webrtc/answer", answer})
		_, _, _ = peer.ReadMessage()
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	camera := &lanCamera{ctx: ctx, origin: upstream.URL, viewers: make(chan struct{}, 1)}
	payload, _ := json.Marshal(lanCameraDescription{Type: "offer", SDP: offer})
	req := func() *http.Request {
		return httptest.NewRequest(http.MethodPost, "/call/webrtc_local", strings.NewReader(base64.StdEncoding.EncodeToString(payload)))
	}
	result := httptest.NewRecorder()
	camera.call(result, req())
	body, err := base64.StdEncoding.DecodeString(result.Body.String())
	var description lanCameraDescription
	if result.Code != http.StatusOK || err != nil || json.Unmarshal(body, &description) != nil ||
		description.Type != "answer" || description.SDP != answer {
		t.Fatalf("unexpected signaling reply: HTTP %d", result.Code)
	}
	select {
	case <-closed:
		t.Fatal("camera session closed when the HTTP response ended")
	default:
	}
	extra := httptest.NewRecorder()
	camera.call(extra, req())
	if extra.Code != http.StatusServiceUnavailable {
		t.Fatalf("camera accepted a viewer over its session limit: HTTP %d", extra.Code)
	}
	cancel()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("bridge cancellation did not close the camera peer")
	}
}
