package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestVideoICEServerLimits(t *testing.T) {
	valid := []byte(`[{"urls":["stun:127.0.0.1:3478","turn:127.0.0.1:3478?transport=udp","turn:127.0.0.1:3478?transport=tcp"],"username":"fixture-user","credential":"fixture-password","jwtToken":"must-not-forward"}]`)
	var counts videoICEEndpointCounts
	servers, err := parseVideoICEServers(valid, &counts)
	if err != nil || len(servers) != 1 || len(servers[0].URLs) != 2 {
		t.Fatal("supported ICE URLs not normalized")
	}
	if counts != (videoICEEndpointCounts{turnUDP: 1, turnTCP: 1}) {
		t.Fatalf("unexpected TURN endpoint counts: %+v", counts)
	}
	payload, _ := json.Marshal(cameraICEConfig{servers})
	if bytes.Contains(payload, []byte("must-not-forward")) || bytes.Contains(payload, []byte("jwtToken")) {
		t.Fatal("Cloud token entered camera payload")
	}
	var result map[string]json.RawMessage
	if json.Unmarshal(payload, &result) != nil || len(result) != 1 {
		t.Fatal("invalid session payload")
	}
	for _, raw := range []string{`{}`, `null`, `[{"urls":"turn:127.0.0.1:3478"}]`, `[{"urls":"stun:127.0.0.1:65536"}]`, `[{"urls":"stun:user@host"}]`, `[{"urls":"file:/tmp/fixture"}]`} {
		if _, err := parseVideoICEServers([]byte(raw), &counts); err == nil {
			t.Error("invalid ICE configuration accepted")
		}
	}
	filtered, err := parseVideoICEServers([]byte(`[{"urls":"turns:127.0.0.1:5349","username":"fixture","credential":"fixture"}]`), &counts)
	if err != nil || len(filtered) != 0 {
		t.Fatal("unsupported server prevented active ICE fallback")
	}
	if counts != (videoICEEndpointCounts{turnSecure: 1}) {
		t.Fatalf("unexpected filtered secure TURN endpoint count: %+v", counts)
	}
	if safeCandidateType("private-endpoint") != "none" {
		t.Fatal("untrusted diagnostic value was exposed")
	}
}
func TestCloudVideoRelayICEConfiguration(t *testing.T) { testCloudVideoRelay(t, false, true) }
