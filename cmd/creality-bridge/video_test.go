package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestCloudVideoRoute(t *testing.T) {
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"example-device"}`))
	target, _, ok := cloudVideoURL("global", "fixture."+payload+".signature")
	if !ok || target != "wss://api.crealitycloud.com/api/cxy/ws/webrtc/signal/push/example-device" {
		t.Fatal("unexpected route")
	}
	invalid := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"../../../unsafe"}`))
	if _, _, ok := cloudVideoURL("global", "fixture."+invalid+".signature"); ok {
		t.Error("invalid subject accepted")
	}
	expired := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"example-device","exp":1}`))
	if _, _, ok := cloudVideoURL("global", "fixture."+expired+".signature"); ok {
		t.Error("expired signaling token accepted")
	}
	v := newCloudVideo("global", "")
	v.update("fixture."+expired+".signature", nil)
	if v.currentToken() != "" || v.deviceName() != "" {
		t.Error("expired signaling token remained available for uploads")
	}
}

func TestSharedMediaTokenAliases(t *testing.T) {
	v := newCloudVideo("global", "")
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"example-device"}`))
	token := "fixture." + payload + ".signature"
	v.sharedToken([]byte(fmt.Sprintf(`{"jwtToken":%q,"token":"fixture\u002e%s.signature","unrelated":1}`, token, payload)))
	if v.currentToken() != token || v.deviceName() != "example-device" {
		t.Fatal("equivalent decoded aliases did not set the media token")
	}
	for _, malformed := range []string{
		fmt.Sprintf(`{"token":"next.%s.signature","jwtToken":%q}`, payload, token),
		fmt.Sprintf(`{"token":"next.%s.signature"} {}`, payload),
		fmt.Sprintf(`{"token":"next.%s.signature","jwtToken":null}`, payload),
	} {
		v.sharedToken([]byte(malformed))
		if v.currentToken() != token {
			t.Fatal("malformed update replaced the media token")
		}
	}
}

func TestCloudVideoRelayOwnsNoMedia(t *testing.T) {
	testCloudVideoRelay(t, false)
}

func TestCloudVideoRelayClosesTerminalSession(t *testing.T) {
	testCloudVideoRelay(t, true)
}

func testCloudVideoRelay(t *testing.T, closeTerminal bool, options ...bool) {
	fullICE := len(options) > 0 && options[0]
	t.Helper()
	candidates := make(chan string, 2)
	closed := make(chan struct{}, 4)
	var terminal atomic.Bool
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/capabilities" {
			if fullICE {
				fmt.Fprint(w, `{"version":1,"signaling":"/api/ws","answerer":true,"session_lifetime":"websocket","ice_config_version":1}`)
			} else {
				fmt.Fprint(w, `{"version":1,"signaling":"/api/ws","answerer":true,"session_lifetime":"websocket"}`)
			}
			return
		}
		if r.URL.Path != "/api/ws" || r.URL.Query().Get("src") != "chamber" {
			http.NotFound(w, r)
			return
		}
		socket, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error("camera websocket upgrade failed")
			return
		}
		defer socket.Close()
		defer func() { closed <- struct{}{} }()
		var request cameraMessage
		if socket.ReadJSON(&request) != nil || request.Type != "webrtc/session" ||
			socket.WriteJSON(map[string]any{"type": "webrtc/session", "value": map[string]any{"version": 1, "id": 1}}) != nil {
			t.Error("invalid camera identity exchange")
			return
		}
		if fullICE {
			var setup struct {
				Type  string
				Value cameraICEConfig
			}
			if socket.ReadJSON(&setup) != nil || setup.Type != "webrtc/config" || len(setup.Value.ICEServers) != 1 || setup.Value.ICEServers[0].Credential != "fixture-password" {
				t.Error("ICE settings not passed to camera")
				return
			}
			if socket.WriteJSON(map[string]any{"type": "webrtc/config", "value": map[string]int{"version": 1}}) != nil {
				return
			}
		}
		if socket.ReadJSON(&request) != nil || request.Type != "webrtc/offer" {
			t.Error("invalid camera signaling exchange")
			return
		}
		if request.Value == "rejected-offer" {
			socket.WriteJSON(cameraMessage{"error", "unsupported offer"})
			return
		}
		if socket.WriteJSON(cameraMessage{"webrtc/answer", "answer-for-" + request.Value}) != nil {
			return
		}
		if socket.ReadJSON(&request) != nil || request.Type != "webrtc/candidate" {
			t.Error("candidate was not delivered")
			return
		}
		candidates <- request.Value
		if fullICE {
			if socket.WriteJSON(map[string]any{"type": "webrtc/candidate", "value": "candidate:relay 1 UDP 123 192.0.2.5 5001 typ relay", "sdpMid": "video", "sdpMLineIndex": 1}) != nil {
				return
			}
		}
		for socket.ReadJSON(&request) == nil {
			if request.Type != "webrtc/session" {
				t.Error("unexpected camera message")
				return
			}
			state := "connected"
			if terminal.Load() {
				state = "closed"
			}
			if socket.WriteJSON(map[string]any{"type": "webrtc/session", "value": map[string]any{"version": 1, "id": 1, "state": state}}) != nil {
				return
			}
		}
	}))
	defer camera.Close()
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		socket, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error("Cloud websocket upgrade failed")
			return
		}
		defer socket.Close()
		socket.SetReadDeadline(time.Now().Add(8 * time.Second))
		var join struct {
			Action string
			Token  map[string]string
		}
		if socket.ReadJSON(&join) != nil || join.Action != "join" || join.Token["jwtToken"] != "fake-token" {
			t.Error("incorrect Cloud join")
			return
		}
		if fullICE {
			if socket.WriteJSON(map[string]any{"action": "join", "iceServers": []map[string]any{{"urls": []string{"turn:127.0.0.1:3478?transport=udp", "turn:127.0.0.1:3478?transport=tcp"}, "username": "fixture-user", "credential": "fixture-password"}}}) != nil {
				return
			}
		}
		for index, id := range []string{"peer-one", "peer-two", "peer-one"} {
			offer := fmt.Sprintf("offer-%s-%d", id, index)
			if socket.WriteJSON(map[string]any{"action": "ice_msg", "from": id, "sdpMessage": map[string]any{
				"type": "offer", "data": map[string]string{"type": "offer", "sdp": offer},
			}}) != nil {
				return
			}
			var answer struct {
				To  string
				SDP struct {
					Type string
					Data struct{ SDP string }
				} `json:"sdpmessage"`
			}
			if socket.ReadJSON(&answer) != nil || answer.To != id || answer.SDP.Type != "answer" || answer.SDP.Data.SDP != "answer-for-"+offer {
				t.Errorf("answer not routed to %s", id)
				return
			}
			if socket.WriteMessage(websocket.TextMessage, []byte(`{"action":`)) != nil {
				return
			}
			candidate := "candidate:" + id + " 1 UDP 123 192.0.2.4 5000 typ host"
			for _, value := range []string{
				"candidate:tcp 1 TCP 123 192.0.2.4 9 typ host tcptype active",
				candidate,
			} {
				if socket.WriteJSON(map[string]any{"action": "ice_msg", "from": id, "sdpMessage": map[string]any{
					"type": "candidate", "data": map[string]string{"candidate": value},
				}}) != nil {
					return
				}
			}
			select {
			case got := <-candidates:
				if got != candidate {
					t.Errorf("candidate not routed to %s", id)
				}
			case <-time.After(2 * time.Second):
				t.Error("camera did not receive candidate")
				return
			}
			if fullICE {
				var report struct {
					SDP struct {
						Type string
						Data struct {
							Candidate, SDPMid string
							SDPMLineIndex     int
						}
					} `json:"sdpmessage"`
				}
				if socket.ReadJSON(&report) != nil || report.SDP.Type != "candidate" || report.SDP.Data.SDPMid != "video" || report.SDP.Data.SDPMLineIndex != 1 {
					t.Error("camera candidate not forwarded with media metadata")
					return
				}
			}
			if index == 2 {
				select {
				case <-closed:
				case <-time.After(2 * time.Second):
					t.Error("replacement offer did not close the previous camera session")
				}
				for peers := 0; peers < 2; {
					var report struct {
						Action    string
						PushState struct{ PCPool []cloudPeerState }
					}
					if socket.ReadJSON(&report) != nil || report.Action != "push_state" {
						t.Error("Cloud peer state was not reported")
						return
					}
					peers = len(report.PushState.PCPool)
					for _, state := range report.PushState.PCPool {
						if state.ICEState != "connected" || state.ConnectedTime <= 0 ||
							(state.ClientID != "peer-one" && state.ClientID != "peer-two") {
							t.Errorf("invalid Cloud peer state: %+v", state)
						}
					}
				}
			}
		}
		if socket.WriteJSON(map[string]any{"action": "ice_msg", "from": "peer-one", "sdpMessage": map[string]any{
			"type": "offer", "data": map[string]string{"type": "offer", "sdp": "rejected-offer"},
		}}) != nil {
			return
		}
		var removal struct {
			Action    string
			PushState struct{ PCPool []cloudPeerState }
		}
		if socket.ReadJSON(&removal) != nil || removal.Action != "push_state" ||
			len(removal.PushState.PCPool) != 1 || removal.PushState.PCPool[0].ClientID != "peer-two" {
			t.Errorf("failed replacement left stale peer state: %+v", removal)
		}
		for range 2 {
			select {
			case <-closed:
			case <-time.After(2 * time.Second):
				t.Error("replacement rejection did not close both camera sockets")
				return
			}
		}
		if !closeTerminal {
			return
		}
		terminal.Store(true)
		for _, count := range []int{1, 0} {
			if socket.ReadJSON(&removal) != nil || removal.Action != "push_state" ||
				len(removal.PushState.PCPool) != count ||
				(count == 1 && removal.PushState.PCPool[0].ICEState != "closed") {
				t.Errorf("expected terminal state then removal, got %+v", removal)
				return
			}
		}
		select {
		case <-closed:
		case <-time.After(2 * time.Second):
			t.Error("closed camera session kept its WebSocket open")
		}
	}))
	defer cloud.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	video := newCloudVideo("global", camera.URL)
	video.relay(ctx, "ws"+strings.TrimPrefix(cloud.URL, "http"), "fake-token")
	if !closeTerminal {
		select {
		case <-closed:
		case <-ctx.Done():
			t.Fatal("camera session remained open after signaling disconnected")
		}
	}
	if ctx.Err() != nil {
		t.Fatal("Cloud signaling did not exit after camera session cleanup")
	}
}

func TestSignalHeartbeatExpiresWithoutPong(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ping := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		socket, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error("fixture websocket upgrade failed")
			return
		}
		defer socket.Close()
		socket.SetPingHandler(func(string) error {
			select {
			case ping <- struct{}{}:
			default:
			}
			return nil
		})
		socket.ReadMessage()
	}))
	defer server.Close()
	socket, _, err := websocket.DefaultDialer.DialContext(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	stop := signalHeartbeat(ctx, socket, 10*time.Millisecond, 250*time.Millisecond)
	defer stop()
	if _, _, err := socket.ReadMessage(); err == nil {
		t.Fatal("silent websocket remained open")
	}
	select {
	case <-ping:
	default:
		t.Fatal("heartbeat sent no ping")
	}
}
