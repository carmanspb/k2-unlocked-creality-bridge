package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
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

func TestCloudVideoDefersSameDeviceRenewalWhileStreaming(t *testing.T) {
	payload := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(
		`{"sub":"device","exp":%d}`, time.Now().Add(time.Minute).Unix())))
	active := "fixture." + payload + ".original"
	renewed := "fixture." + payload + ".renewed"
	video := newCloudVideo("global", "")
	video.token, video.signalingToken = active, active
	session, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	video.cancel = cancel
	video.setViewers(true, true)

	if !video.update(renewed, nil) || video.currentToken() != renewed {
		t.Fatal("renewal did not retain the latest token for reconnect")
	}
	if session.Err() != nil || !video.awaitingRenewal() {
		t.Fatal("same-device renewal interrupted the existing stream")
	}
	video.setViewers(false, true)
	if session.Err() != nil || !video.awaitingRenewal() {
		t.Fatal("renewal interrupted negotiation of a replacement viewer")
	}
	video.setViewers(false, false)
	if context.Cause(session) != errVideoTokenChanged {
		t.Fatal("signaling did not reconnect when the last viewer left")
	}
	select {
	case <-video.wake:
	default:
		t.Fatal("renewal did not wake the reconnect loop")
	}
}

func TestCloudVideoRenewalImmediateWhenRequired(t *testing.T) {
	expires := fmt.Sprintf(`,"exp":%d`, time.Now().Add(time.Minute).Unix())
	token := func(device, expiry, signature string) string {
		payload := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"sub":%q%s}`, device, expiry)))
		return "fixture." + payload + "." + signature
	}
	disabled := false
	for _, tc := range []struct {
		name, currentExpiry, nextDevice string
		streaming                       bool
		enabled                         *bool
		cause                           error
	}{
		{"different device", expires, "other", true, nil, errVideoTokenChanged},
		{"no declared expiry", "", "device", true, nil, errVideoTokenChanged},
		{"idle", expires, "device", false, nil, errVideoTokenChanged},
		{"disabled", expires, "device", true, &disabled, errVideoDisabled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			active := token("device", tc.currentExpiry, "original")
			video := newCloudVideo("global", "")
			video.token, video.signalingToken = active, active
			session, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			video.cancel = cancel
			video.setViewers(tc.streaming, tc.streaming)
			if !video.update(token(tc.nextDevice, expires, "renewed"), tc.enabled) {
				t.Fatal("token update was rejected")
			}
			if context.Cause(session) != tc.cause || video.awaitingRenewal() {
				t.Fatalf("wrong renewal behavior: close reason %v, pending %t", context.Cause(session), video.awaitingRenewal())
			}
		})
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

func TestCloudVideoRetriesEarlyCameraFailures(t *testing.T) {
	const full = "Camera viewer limit reached: 3 of 3 slots in use. Close another camera stream and retry."
	for _, tc := range []struct {
		name, rejection               string
		rejectCount, expectedAttempts int
		wantLimit, wantAnswer         bool
	}{
		{"slot released", full, 1, 2, false, true},
		{"slots stay occupied", full, 4, 4, true, false},
		{"socket closed before identity", "", 1, 2, false, true},
		{"other camera error", "Unknown camera stream", 1, 1, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				socket, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer socket.Close()
				if int(requests.Add(1)) <= tc.rejectCount {
					if tc.rejection != "" {
						socket.WriteJSON(cameraMessage{"error", tc.rejection})
					}
					return
				}
				var request cameraMessage
				if socket.ReadJSON(&request) != nil || request.Type != "webrtc/session" {
					t.Error("missing camera identity request")
					return
				}
				if socket.WriteJSON(map[string]any{"type": "webrtc/session", "value": map[string]int{"version": 1, "id": 1}}) != nil {
					return
				}
				if socket.ReadJSON(&request) != nil || request != (cameraMessage{"webrtc/offer", "fixture-offer"}) {
					t.Error("replacement camera never received the offer")
					return
				}
				socket.WriteJSON(cameraMessage{"webrtc/answer", "fixture-answer"})
			}))
			defer camera.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			endpoint := "ws" + strings.TrimPrefix(camera.URL, "http")
			peer, answer, attempts, err := cameraAnswerWithRetry(ctx, &websocket.Dialer{}, endpoint, "fixture-offer")
			if peer != nil {
				peer.Close()
			}
			if attempts != tc.expectedAttempts || int(requests.Load()) != tc.expectedAttempts ||
				errors.Is(err, errCameraViewerLimit) != tc.wantLimit || (err == nil && answer == "fixture-answer") != tc.wantAnswer {
				t.Fatalf("attempts %d, requests %d, answer %q, error %v", attempts, requests.Load(), answer, err)
			}
		})
	}
}

func TestCloudVideoUsesReservedListenerAndReportsCapacity(t *testing.T) {
	var reservedAttempts atomic.Int32
	reserved := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ws" || r.URL.Query().Get("src") != "chamber" {
			t.Error("unexpected reserved camera endpoint")
			return
		}
		socket, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer socket.Close()
		reservedAttempts.Add(1)
		socket.WriteJSON(cameraMessage{"error", "Camera viewer limit reached: 4 of 4 slots in use."})
	}))
	defer reserved.Close()
	reservedPort := strings.TrimPrefix(reserved.URL, "http://127.0.0.1:")
	normal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/capabilities" {
			t.Error("cloud viewer used the normal camera listener")
			return
		}
		fmt.Fprintf(w, `{"version":1,"signaling":"/api/ws","answerer":true,"session_lifetime":"websocket","bridge_viewer_port":%s}`, reservedPort)
	}))
	defer normal.Close()
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		socket, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer socket.Close()
		socket.SetReadDeadline(time.Now().Add(3 * time.Second))
		var join struct{ Action string }
		if socket.ReadJSON(&join) != nil || join.Action != "join" {
			t.Error("cloud join missing")
			return
		}
		if err := socket.WriteJSON(map[string]any{"action": "ice_msg", "from": "fixture-viewer",
			"sdpMessage": map[string]any{"type": "offer", "data": map[string]string{"type": "offer", "sdp": "fixture"}}}); err != nil {
			t.Error(err)
			return
		}
		var report struct {
			Action    string
			PushState struct{ PCPool []cloudPeerState }
		}
		if socket.ReadJSON(&report) != nil || report.Action != "push_state" || len(report.PushState.PCPool) != 1 ||
			report.PushState.PCPool[0].ClientID != "fixture-viewer" || report.PushState.PCPool[0].ICEState != "failed" {
			t.Errorf("cloud viewer limit did not report a failed peer: %+v", report)
		}
	}))
	defer cloud.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	video := newCloudVideo("global", normal.URL)
	video.relay(ctx, "ws"+strings.TrimPrefix(cloud.URL, "http"), "fixture")
	if ctx.Err() != nil || reservedAttempts.Load() != 4 {
		t.Fatalf("reserved camera listener was dialed %d times, context error %v", reservedAttempts.Load(), ctx.Err())
	}
}

func TestCameraViewerLeaseFollowsEachBridgeMode(t *testing.T) {
	opened := make(chan string, 2)
	closed := make(chan string, 2)
	private := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		socket, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer socket.Close()
		mode := strings.TrimPrefix(r.URL.Path, "/api/bridge/")
		opened <- mode
		socket.ReadMessage()
		closed <- mode
	}))
	defer private.Close()
	port := strings.TrimPrefix(private.URL, "http://127.0.0.1:")
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"version":1,"signaling":"/api/ws","answerer":true,"session_lifetime":"websocket","bridge_viewer_port":%s}`, port)
	}))
	defer primary.Close()
	var cfg registration.Config
	cfg.Printer.CameraBaseURL = primary.URL
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	expect := func(events <-chan string, mode string) {
		t.Helper()
		select {
		case got := <-events:
			if got != mode {
				t.Fatalf("camera viewer lease = %q, want %q", got, mode)
			}
		case <-ctx.Done():
			t.Fatalf("camera viewer lease for %q did not change", mode)
		}
	}
	stopCloud := startCameraViewerLease(ctx, cfg, "cloud")
	defer stopCloud()
	expect(opened, "cloud")
	stopPrint := startCameraViewerLease(ctx, cfg, "print")
	defer stopPrint()
	expect(opened, "print")
	stopPrint()
	expect(closed, "print")
	stopCloud()
	expect(closed, "cloud")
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
