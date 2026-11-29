package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const maxSignalFrame = 64 * 1024

var videoID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type cloudVideo struct {
	logger         *slog.Logger
	nextSession    atomic.Uint64
	mu             sync.Mutex
	camera, region string
	token          string
	enabled        bool
	wake           chan struct{}
	cancel         context.CancelFunc
	online         atomic.Bool
	saveToken      func(string) error
}

func newCloudVideo(region, camera string) *cloudVideo {
	return &cloudVideo{camera: strings.TrimRight(camera, "/"), region: region, enabled: true, wake: make(chan struct{}, 1)}
}

func cloudVideoURL(region, token string) (string, time.Time, bool) {
	if len(token) > 8192 {
		return "", time.Time{}, false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", time.Time{}, false
	}
	for _, part := range parts {
		if part == "" || strings.Trim(part, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-") != "" {
			return "", time.Time{}, false
		}
	}
	data, err := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		Sub string
		Exp *int64
	}
	if err != nil || json.Unmarshal(data, &claims) != nil || !videoID.MatchString(claims.Sub) {
		return "", time.Time{}, false
	}
	var expiry time.Time
	if claims.Exp != nil {
		expiry = time.Unix(*claims.Exp, 0)
		if !time.Now().Before(expiry) {
			return "", time.Time{}, false
		}
	}
	host := "api.crealitycloud.com"
	if region == "cn" {
		host = "api.crealitycloud.cn"
	}
	// The subject is a route segment. The Cloud authenticates the token at join.
	return "wss://" + host + "/api/cxy/ws/webrtc/signal/push/" + claims.Sub, expiry, true
}

func (v *cloudVideo) currentToken() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, _, valid := cloudVideoURL(v.region, v.token); !valid {
		return ""
	}
	return v.token
}

func (v *cloudVideo) deviceName() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	location, _, ok := cloudVideoURL(v.region, v.token)
	if !ok {
		return ""
	}
	return location[strings.LastIndex(location, "/")+1:]
}

func (v *cloudVideo) update(token string, enabled *bool) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if (token == "" || v.token == token) && (enabled == nil || v.enabled == *enabled) {
		return true
	}
	if token != "" && v.token != token {
		if v.saveToken != nil && v.saveToken(token) != nil {
			return false
		}
		v.token = token
	}
	if enabled != nil {
		v.enabled = *enabled
	}
	if v.cancel != nil {
		v.cancel()
	}
	select {
	case v.wake <- struct{}{}:
	default:
	}
	return true
}

func (v *cloudVideo) recognizes(params map[string]json.RawMessage) bool {
	return params["jwtToken"] != nil || params["token"] != nil || params["livestream"] != nil || params["video"] != nil
}

func (v *cloudVideo) command(params map[string]json.RawMessage) []byte {
	var token string
	tokenField := "jwtToken"
	if params[tokenField] == nil {
		tokenField = "token"
	}
	if raw := params[tokenField]; raw != nil {
		if json.Unmarshal(raw, &token) != nil {
			return controlReply(false)
		}
		if _, _, valid := cloudVideoURL(v.region, token); !valid {
			return controlReply(false)
		}
	}
	switchField := "livestream"
	if params[switchField] == nil {
		switchField = "video"
	}
	if raw := params[switchField]; raw != nil {
		if v.camera == "" {
			return controlReply(false)
		}
		if len(params) > 2 || (len(params) == 2 && token == "") ||
			(string(raw) != "0" && string(raw) != "1") {
			return controlReply(false)
		}
		enabled := string(raw) == "1"
		if !v.update(token, &enabled) {
			return controlReply(false)
		}
		if enabled {
			return []byte(`{"code":0,"livestream":1}`)
		}
		return []byte(`{"code":0,"livestream":0}`)
	}
	if len(params) != 1 || token == "" {
		return controlReply(false)
	}
	return controlReply(v.update(token, nil))
}

func (v *cloudVideo) sharedToken(body []byte) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	fields, valid := rpcObject(decoder)
	if !valid || decoder.Decode(new(any)) != io.EOF {
		return
	}
	var selected string
	for _, field := range []string{"jwtToken", "token"} {
		if raw := fields[field]; raw != nil {
			var token string
			if json.Unmarshal(raw, &token) != nil || token == "" || (selected != "" && selected != token) {
				return
			}
			selected = token
		}
	}
	if _, _, valid := cloudVideoURL(v.region, selected); valid {
		v.update(selected, nil)
	}
}

func (v *cloudVideo) run(ctx context.Context) {
	for ctx.Err() == nil {
		v.mu.Lock()
		token, enabled := v.token, v.enabled
		session, cancel := context.WithCancel(ctx)
		v.cancel = cancel
		v.mu.Unlock()
		if location, expiry, valid := cloudVideoURL(v.region, token); enabled && valid {
			if expiry.IsZero() {
				v.relay(session, location, token)
			} else {
				expiring, stop := context.WithDeadline(session, expiry)
				v.relay(expiring, location, token)
				stop()
			}
			cancel()
			select {
			case <-ctx.Done():
			case <-v.wake:
			case <-time.After(5 * time.Second):
			}
		} else {
			cancel()
			select {
			case <-ctx.Done():
			case <-v.wake:
			}
		}
	}
}

type videoSignal struct {
	ICEServers json.RawMessage `json:"iceServers"`
	Action     string
	From       string
	SDP        struct {
		Type string
		Data struct {
			Type, SDP string
			Candidate *string
		}
	} `json:"sdpMessage"`
}

type cameraMessage struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

func supportedCameraCandidate(candidate string) bool {
	if candidate == "" {
		return true
	}
	value, ok := strings.CutPrefix(candidate, "candidate:")
	if !ok || len(candidate) > 1024 || strings.IndexFunc(value, func(r rune) bool { return r < 32 || r > 126 }) >= 0 {
		return false
	}
	fields := strings.Fields(value)
	if len(fields) < 8 || len(fields[0]) > 32 || fields[1] != "1" || !strings.EqualFold(fields[2], "udp") ||
		len(fields[4]) > 255 || fields[6] != "typ" {
		return false
	}
	if _, err := strconv.ParseUint(fields[3], 10, 32); err != nil {
		return false
	}
	if _, err := strconv.ParseUint(fields[5], 10, 16); err != nil {
		return false
	}
	return slices.Contains([]string{"host", "srflx", "prflx", "relay"}, fields[7])
}

type cameraPeer struct {
	*websocket.Conn
	write      sync.Mutex
	state      cloudPeerState
	candidates int
}

func (p *cameraPeer) send(message cameraMessage) error {
	p.write.Lock()
	defer p.write.Unlock()
	return sendSignal(p.Conn, message)
}

func (v *cloudVideo) event(stage string, attributes ...any) {
	if v.logger != nil {
		v.logger.Info("Video signaling", append([]any{"stage", stage}, attributes...)...)
	}
}

type cloudPeerState struct {
	ClientID      string `json:"clientId"`
	ICEState      string `json:"iceState"`
	ConnectedTime int64  `json:"connectedTime"`
}

func (v *cloudVideo) relay(ctx context.Context, location, token string) {
	cameraEndpoint, capabilities, err := cameraSignalEndpoint(ctx, v.camera)
	if err != nil {
		return
	}
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	conn, response, err := dialer.DialContext(ctx, location, nil)
	if err != nil {
		if response != nil {
			response.Body.Close()
		}
		return
	}
	v.event("websocket_connected")
	defer v.event("websocket_closed")
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	conn.SetReadLimit(maxSignalFrame)
	if sendSignal(conn, map[string]any{
		"action": "join", "to": "server", "token": map[string]string{"jwtToken": token},
		"clientCtx": map[string]any{"device_brand": "K2Unlocked", "os_version": "linux", "platform_type": 1, "app_version": bridgeVersion},
	}) != nil {
		return
	}
	v.event("join_sent")
	stopHeartbeat := signalHeartbeat(ctx, conn, 20*time.Second, 60*time.Second)
	defer stopHeartbeat()
	v.online.Store(true)
	defer v.online.Store(false)
	var peerMu, cloudWrite sync.Mutex
	sendCloud := func(message any) error {
		cloudWrite.Lock()
		defer cloudWrite.Unlock()
		return sendSignal(conn, message)
	}
	var peerReaders sync.WaitGroup
	peers := make(map[string]*cameraPeer)
	iceServers := make([]videoICEServer, 0)
	publishStates := func() {
		states := make([]cloudPeerState, 0, len(peers))
		for _, peer := range peers {
			if peer.state.ICEState != "" {
				states = append(states, peer.state)
			}
		}
		slices.SortFunc(states, func(a, b cloudPeerState) int { return strings.Compare(a.ClientID, b.ClientID) })
		if sendCloud(map[string]any{"action": "push_state", "to": "server",
			"pushState": map[string]any{"pcPool": states}}) != nil {
			conn.Close()
		}
	}
	pollCtx, stopPoll := context.WithCancel(ctx)
	peerReaders.Add(1)
	go func() {
		defer peerReaders.Done()
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-pollCtx.Done():
				return
			case <-ticker.C:
				peerMu.Lock()
				active := make([]*cameraPeer, 0, len(peers))
				for _, peer := range peers {
					active = append(active, peer)
				}
				peerMu.Unlock()
				for _, peer := range active {
					if peer.send(cameraMessage{"webrtc/session", ""}) != nil {
						peer.Close()
					}
				}
			}
		}
	}()
	defer func() {
		stopPoll()
		conn.Close()
		peerMu.Lock()
		for _, peer := range peers {
			peer.Close()
		}
		peerMu.Unlock()
		peerReaders.Wait()
	}()
	for ctx.Err() == nil {
		kind, payload, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var frame videoSignal
		if kind != websocket.TextMessage || json.Unmarshal(payload, &frame) != nil {
			continue
		}
		if len(frame.ICEServers) > 0 && string(frame.ICEServers) != "null" {
			parsed, err := parseVideoICEServers(frame.ICEServers)
			if err != nil {
				v.event("ice_configuration_rejected")
				continue
			}
			iceServers = parsed
			v.event("ice_configuration_received", "server_count", len(parsed))
		}
		if frame.Action == "join" || frame.Action == "push_online" {
			v.event("join_message_received")
		}
		if frame.Action != "ice_msg" || len(frame.From) == 0 || len(frame.From) > 256 || strings.IndexFunc(frame.From, func(c rune) bool { return c < 33 || c == 127 }) >= 0 {
			continue
		}
		if frame.SDP.Type == "candidate" {
			peerMu.Lock()
			peer := peers[frame.From]
			peerMu.Unlock()
			candidate := frame.SDP.Data.Candidate
			if peer != nil && candidate != nil && peer.candidates < 128 && supportedCameraCandidate(*candidate) {
				peer.candidates++
				if peer.send(cameraMessage{"webrtc/candidate", *candidate}) != nil {
					peer.Close()
				}
			}
			continue
		}
		if frame.SDP.Type != "offer" || frame.SDP.Data.Type != "offer" || frame.SDP.Data.SDP == "" {
			continue
		}
		peerMu.Lock()
		if previous := peers[frame.From]; previous != nil {
			previous.Close()
			delete(peers, frame.From)
			if previous.state.ICEState != "" {
				publishStates()
			}
		}
		full := len(peers) >= 4
		peerMu.Unlock()
		if full {
			continue
		}
		sessionNumber := v.nextSession.Add(1)
		v.event("offer_received", "session", sessionNumber)
		var configuration []cameraICEConfig
		if capabilities.ICEConfigVersion == 1 {
			configuration = []cameraICEConfig{{ICEServers: iceServers}}
		}
		peer, answer, err := cameraAnswer(ctx, &dialer, cameraEndpoint, frame.SDP.Data.SDP, configuration...)
		if err != nil {
			v.event("camera_answer_failed", "session", sessionNumber)
			continue
		}
		if sendCloud(map[string]any{
			"action": "ice_msg", "to": frame.From, "sdpmessage": map[string]any{
				"type": "answer", "data": map[string]string{"type": "answer", "sdp": answer},
			},
		}) != nil {
			peer.Close()
			return
		}
		v.event("answer_forwarded", "session", sessionNumber)
		session := &cameraPeer{Conn: peer}
		id := frame.From
		peerMu.Lock()
		peers[id] = session
		peerMu.Unlock()
		peerReaders.Add(1)
		go func() {
			defer peerReaders.Done()
			defer v.event("camera_session_closed", "session", sessionNumber)
			var lastDiagnostic string
			for {
				var report struct {
					Type  string
					Value json.RawMessage
					MID   string `json:"sdpMid"`
					MLine int    `json:"sdpMLineIndex"`
				}
				if err := session.ReadJSON(&report); err != nil {
					break
				}
				if report.Type == "webrtc/candidate" {
					var candidate string
					if json.Unmarshal(report.Value, &candidate) != nil || !supportedCameraCandidate(candidate) {
						break
					}
					if sendCloud(map[string]any{"action": "ice_msg", "to": id, "sdpmessage": map[string]any{"type": "candidate", "data": map[string]any{"candidate": candidate, "sdpMid": report.MID, "sdpMLineIndex": report.MLine}}}) != nil {
						break
					}
					continue
				}
				var status struct {
					Version      int
					State        string
					Error        string
					ICEConnected bool `json:"ice_connected"`
					AnswerSent   bool `json:"answer_sent"`
					ICE          struct {
						State      string
						LocalType  string `json:"local_candidate_type"`
						RemoteType string `json:"remote_candidate_type"`
					}
				}
				if report.Type != "webrtc/session" || json.Unmarshal(report.Value, &status) != nil || status.Version != 1 {
					continue
				}
				switch status.State {
				case "new", "checking", "connected", "completed", "disconnected", "failed", "closed":
				default:
					continue
				}
				diagnostic := safeVideoError(status.Error) + "/" + status.State + "/" + strconv.FormatBool(status.ICEConnected) + "/" + safeCandidateType(status.ICE.LocalType) + "/" + safeCandidateType(status.ICE.RemoteType)
				if diagnostic != lastDiagnostic {
					v.event("camera_state", "session", sessionNumber, "state", status.State, "error", safeVideoError(status.Error), "answer_sent", status.AnswerSent, "ice_connected", status.ICEConnected, "local_candidate_type", safeCandidateType(status.ICE.LocalType), "remote_candidate_type", safeCandidateType(status.ICE.RemoteType))
					lastDiagnostic = diagnostic
				}
				peerMu.Lock()
				if peers[id] == session && session.state.ICEState != status.State {
					session.state = cloudPeerState{id, status.State, time.Now().Unix()}
					publishStates()
				}
				peerMu.Unlock()
				if status.State == "closed" || status.State == "failed" {
					break
				}
			}
			session.Close()
			peerMu.Lock()
			if peers[id] == session {
				delete(peers, id)
				if session.state.ICEState != "" && pollCtx.Err() == nil {
					publishStates()
				}
			}
			peerMu.Unlock()
		}()
	}
}

// Control frames can be written concurrently with application frames.
func signalHeartbeat(ctx context.Context, conn *websocket.Conn, interval, timeout time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	conn.SetReadDeadline(time.Now().Add(timeout))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(timeout))
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(interval)); err != nil {
					conn.Close()
					return
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func sendSignal(conn *websocket.Conn, message any) error {
	if err := conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	return conn.WriteJSON(message)
}

func localCameraAddress(host string) bool {
	address, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	address = address.Unmap()
	if address.IsLoopback() {
		return true
	}
	if !address.IsPrivate() {
		return false
	}
	interfaces, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, item := range interfaces {
		if prefix, err := netip.ParsePrefix(item.String()); err == nil && prefix.Addr().Unmap() == address {
			return true
		}
	}
	return false
}

type cameraCapabilities struct {
	ICEConfigVersion  int `json:"ice_config_version"`
	Version           int
	Signaling         string
	Answerer, Offerer bool
	LocalTURN         bool   `json:"local_turn"`
	SessionLifetime   string `json:"session_lifetime"`
}

func cameraSignalEndpoint(ctx context.Context, base string) (string, cameraCapabilities, error) {
	u, err := url.Parse(base)
	if err != nil || !localCameraAddress(u.Hostname()) {
		return "", cameraCapabilities{}, errors.New("camera address is not assigned to this host")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/api/capabilities", nil)
	if err != nil {
		return "", cameraCapabilities{}, errors.New("camera capability request failed")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	defer transport.CloseIdleConnections()
	client := http.Client{Transport: transport, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return "", cameraCapabilities{}, errors.New("camera capability request failed")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	var caps cameraCapabilities
	if err != nil || len(data) > 4096 || resp.StatusCode != http.StatusOK || json.Unmarshal(data, &caps) != nil ||
		caps.Version != 1 || !caps.Answerer || caps.Signaling != "/api/ws" || caps.SessionLifetime != "websocket" {
		return "", cameraCapabilities{}, errors.New("camera did not advertise a compatible answerer")
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	u.Path = "/api/ws"
	u.RawQuery = "src=chamber"
	return u.String(), caps, nil
}

func cameraAnswer(ctx context.Context, dialer *websocket.Dialer, endpoint, sdp string, configuration ...cameraICEConfig) (*websocket.Conn, string, error) {
	peer, response, err := dialer.DialContext(ctx, endpoint, nil)
	if err != nil {
		if response != nil {
			response.Body.Close()
		}
		return nil, "", err
	}
	stop := context.AfterFunc(ctx, func() { peer.Close() })
	defer stop()
	peer.SetReadLimit(maxSignalFrame)
	var identity struct {
		Type  string
		Value struct{ Version, ID int }
	}
	var answer cameraMessage
	if err := peer.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil ||
		sendSignal(peer, cameraMessage{"webrtc/session", ""}) != nil ||
		peer.ReadJSON(&identity) != nil || identity.Type != "webrtc/session" ||
		identity.Value.Version != 1 || identity.Value.ID < 1 {
		peer.Close()
		return nil, "", errors.New("camera did not identify session")
	}
	if len(configuration) > 0 {
		var acknowledgment struct {
			Type  string
			Value struct{ Version int }
		}
		if sendSignal(peer, map[string]any{"type": "webrtc/config", "value": configuration[0]}) != nil || peer.ReadJSON(&acknowledgment) != nil || acknowledgment.Type != "webrtc/config" || acknowledgment.Value.Version != 1 {
			peer.Close()
			return nil, "", errors.New("camera did not accept ICE configuration")
		}
	}
	if sendSignal(peer, cameraMessage{"webrtc/offer", sdp}) != nil ||
		peer.ReadJSON(&answer) != nil || answer.Type != "webrtc/answer" || answer.Value == "" {
		peer.Close()
		return nil, "", errors.New("camera did not answer offer")
	}
	if err := peer.SetReadDeadline(time.Time{}); err != nil {
		peer.Close()
		return nil, "", err
	}
	return peer, answer.Value, nil
}
