package main

import (
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

type videoICEServer struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username,omitempty"`
	Credential string   `json:"credential,omitempty"`
}
type cameraICEConfig struct {
	ICEServers []videoICEServer `json:"iceServers"`
}

type videoICEEndpointCounts struct {
	turnUDP, turnTCP, turnSecure int
}

// Copy only ICE configuration. Cloud authorization tokens never enter this payload.
func parseVideoICEServers(raw json.RawMessage, counts *videoICEEndpointCounts) ([]videoICEServer, error) {
	if len(raw) > 32768 {
		return nil, errors.New("invalid ICE server configuration")
	}
	var input []struct {
		URLs           json.RawMessage `json:"urls"`
		Username       string          `json:"username"`
		Credential     string          `json:"credential"`
		CredentialType string          `json:"credentialType"`
	}
	if json.Unmarshal(raw, &input) != nil || len(input) > 8 || string(raw) == "null" {
		return nil, errors.New("invalid ICE server configuration")
	}
	result := make([]videoICEServer, 0, len(input))
	var endpoints videoICEEndpointCounts
	for _, server := range input {
		var urls []string
		var single string
		if json.Unmarshal(server.URLs, &single) == nil {
			urls = []string{single}
		} else if json.Unmarshal(server.URLs, &urls) != nil {
			return nil, errors.New("invalid ICE URLs")
		}
		if (server.CredentialType != "" && server.CredentialType != "password") || len(urls) == 0 || len(urls) > 8 || len(server.Username) > 512 || len(server.Credential) > 512 || strings.ContainsRune(server.Username, 0) || strings.ContainsRune(server.Credential, 0) {
			return nil, errors.New("invalid ICE configuration limits")
		}
		accepted := make([]string, 0, len(urls))
		for _, value := range urls {
			supported, turn, err := supportedVideoICEURL(value)
			if err != nil {
				return nil, err
			}
			if !supported {
				switch {
				case strings.HasPrefix(value, "turns:"):
					endpoints.turnSecure++
				case strings.HasPrefix(value, "turn:") && strings.HasSuffix(value, "?transport=tcp"):
					endpoints.turnTCP++
				}
				continue
			}
			if turn {
				endpoints.turnUDP++
				if server.Username == "" || server.Credential == "" || endpoints.turnUDP > 4 {
					return nil, errors.New("invalid TURN configuration")
				}
			}
			accepted = append(accepted, value)
		}
		if len(accepted) > 0 {
			result = append(result, videoICEServer{accepted, server.Username, server.Credential})
		}
	}
	*counts = endpoints
	return result, nil
}
func supportedVideoICEURL(value string) (supported, turn bool, err error) {
	bad := errors.New("invalid ICE URL")
	if len(value) > 320 {
		return false, false, bad
	}
	scheme, rest, ok := strings.Cut(value, ":")
	if !ok {
		return false, false, bad
	}
	if scheme == "turns" || scheme == "stuns" {
		return false, false, nil
	}
	if scheme != "stun" && scheme != "turn" {
		return false, false, bad
	}
	hostPort, query, hasQuery := strings.Cut(rest, "?")
	if hasQuery && query != "transport=udp" {
		if query == "transport=tcp" {
			return false, false, nil
		}
		return false, false, bad
	}
	host := hostPort
	if strings.Contains(hostPort, ":") {
		var port string
		host, port, err = net.SplitHostPort(hostPort)
		if err != nil {
			return false, false, bad
		}
		n, e := strconv.Atoi(port)
		if e != nil || n < 1 || n > 65535 {
			return false, false, bad
		}
	}
	if host == "" || len(host) > 255 || strings.Trim(host, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-.") != "" {
		return false, false, bad
	}
	if ip, e := netip.ParseAddr(host); e == nil && !ip.Is4() {
		return false, false, nil
	}
	return true, scheme == "turn", nil
}

func safeCandidateType(value string) string {
	switch value {
	case "host", "srflx", "prflx", "relay":
		return value
	default:
		return "none"
	}
}

func safeVideoError(value string) string {
	switch value {
	case "relay_unavailable", "ice_failed", "connection_closed", "transport_failed", "offer_timeout", "dtls_timeout", "ice_timeout":
		return value
	default:
		return "none"
	}
}
