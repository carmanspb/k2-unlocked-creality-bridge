package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

var errMoonrakerUnavailable = errors.New("Moonraker is unavailable")

type moonraker struct {
	lanUploadActive    atomic.Bool
	storage            *transferStorage
	temporaryDirectory string
	cfsReadback        cfsReadback
	lan                atomic.Pointer[lanService]
	baseURL            string
	client             *http.Client

	// Order cancellation from either client after pending Cloud print work.
	printCancelMu sync.Mutex
	transfers     atomic.Pointer[cloudTransfers]

	// Serialize Cloud upload submission with deletion from either client.
	timelapseMu       sync.Mutex
	timelapseUploader *timelapseUploads
}

func newMoonraker(baseURL string) (*moonraker, error) {
	if baseURL == "" {
		return nil, errors.New("moonraker_url is required")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &moonraker{baseURL: strings.TrimRight(baseURL, "/"), client: &http.Client{
		Transport: transport,
		Timeout:   3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}, nil
}

func (m *moonraker) query(ctx context.Context, objects url.Values, status any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		m.baseURL+"/printer/objects/query?"+objects.Encode(), nil)
	if err != nil {
		return errors.New("could not prepare Moonraker request")
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return errMoonrakerUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusServiceUnavailable {
		return errMoonrakerUnavailable
	}
	if resp.StatusCode != http.StatusOK {
		return errors.New("Moonraker rejected the object query")
	}
	var reply struct {
		Result struct {
			Status json.RawMessage
		}
	}
	const limit = 1024 * 1024
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit || json.Unmarshal(body, &reply) != nil ||
		len(reply.Result.Status) == 0 {
		return errors.New("invalid Moonraker object response")
	}
	if raw, ok := status.(*json.RawMessage); ok {
		*raw = reply.Result.Status
	} else if json.Unmarshal(reply.Result.Status, status) != nil {
		return errors.New("invalid Moonraker object response")
	}
	return nil
}

type readiness struct {
	Webhooks struct{ State string }
}

func checkMoonraker(ctx context.Context, cfg registration.Config) error {
	m, err := newMoonraker(cfg.MoonrakerURL)
	if err != nil {
		return err
	}
	defer m.client.CloseIdleConnections()
	controls := cfg.Printer.Controls
	controls.BackendProfile = cfg.Printer.BackendProfile
	if controls.BackendProfile != "" {
		controls.PeripheralProfile = selectedBackend(controls).CommandsProfile
	}
	if _, _, err := snapshot(ctx, m, configuredChamber(configuredBackendLimits(ctx, m), selectedBackend(controls).Heaters["chamber"]), controls); err != nil {
		return err
	}
	if timelapseRoot := cfg.Printer.TimelapseRoot; timelapseRoot != "" {
		var files []gcodeFile
		if err := m.fileQuery(ctx, "/server/files/list", url.Values{"root": {timelapseRoot}}, &files); err != nil {
			return errors.New("Moonraker could not list the configured timelapse root")
		}
	}
	return nil
}

func (m *moonraker) printAction(ctx context.Context, action string) error {
	if action == "cancel" {
		// Admission shares this lock; a new transfer cannot race past Stop.
		// Workers never take it, so cancellation can wait for their final
		// handoff before asking Moonraker to stop any accepted print.
		m.printCancelMu.Lock()
		defer m.printCancelMu.Unlock()
		if transfers := m.transfers.Load(); transfers != nil {
			transfers.stop()
		}
	}
	return m.post(ctx, "/printer/print/"+action, "{}")
}

func (m *moonraker) script(ctx context.Context, command string) error {
	body, err := json.Marshal(map[string]string{"script": command})
	if err != nil {
		return err
	}
	return m.post(ctx, "/printer/gcode/script", string(body))
}

func (m *moonraker) post(ctx context.Context, endpoint, body string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		m.baseURL+endpoint, strings.NewReader(body))
	if err != nil {
		return errors.New("could not prepare Moonraker print action")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		return errors.New("Moonraker print action result unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New("Moonraker rejected the print action")
	}
	const limit = 64 * 1024
	replyBody, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var reply struct{ Result string }
	if err != nil || len(replyBody) > limit || json.Unmarshal(replyBody, &reply) != nil || reply.Result != "ok" {
		return errors.New("Moonraker did not acknowledge the print action")
	}
	return nil
}
