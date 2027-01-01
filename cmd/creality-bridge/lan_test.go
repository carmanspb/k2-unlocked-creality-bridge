package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
	"github.com/gorilla/websocket"
	"golang.org/x/net/dns/dnsmessage"
)

func TestLANDiscoveryOnlyServesIdentity(t *testing.T) {
	service := &lanService{cfg: registration.Config{
		LAN:     registration.LANConfig{DiscoveryOnly: true},
		Printer: registration.PrinterConfig{Model: "K2 Plus", MAC: "020000000008"},
	}}
	handler := service.httpHandler()
	for _, route := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/info", http.StatusOK},
		{http.MethodGet, "/downloads/thumbnail/sample.png", http.StatusNotFound},
		{http.MethodPost, "/upload/sample.gcode", http.StatusNotFound},
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(route.method, route.path, nil))
		if response.Code != route.status {
			t.Errorf("%s %s returned HTTP %d, want %d", route.method, route.path, response.Code, route.status)
		}
	}
}

func TestLANCameraAdvertisement(t *testing.T) {
	// Creality Print's Device view uses webrtcSupport. The Send to LAN
	// Printer dialog also requires the video field before it opens a peer.
	for _, tc := range []struct {
		name      string
		lan       registration.LANConfig
		port      int
		wantVideo int
	}{
		{"enabled", registration.LANConfig{Camera: true}, 1984, 1},
		{"disabled", registration.LANConfig{}, 1984, 0},
		{"no camera", registration.LANConfig{}, 0, 0},
		{"discovery only", registration.LANConfig{DiscoveryOnly: true}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend, err := newMoonraker("http://backend.example.test")
			if err != nil {
				t.Fatal(err)
			}
			service := &lanService{
				ctx: context.Background(),
				cfg: registration.Config{
					LAN: tc.lan,
					Printer: registration.PrinterConfig{
						Model: "K2 Plus", MAC: "020000000008", CameraPort: tc.port,
					},
				},
				backend: backend,
			}
			checkCamera := func(identity map[string]any) {
				t.Helper()
				if identity["video"] != float64(tc.wantVideo) {
					t.Errorf("camera presence = %v, want %d", identity["video"], tc.wantVideo)
				}
				if tc.wantVideo == 1 {
					if identity["webrtcSupport"] != float64(1) {
						t.Errorf("WebRTC support = %v, want 1", identity["webrtcSupport"])
					}
				} else if _, ok := identity["webrtcSupport"]; ok {
					t.Errorf("disabled camera unexpectedly advertised WebRTC support")
				}
			}

			response := httptest.NewRecorder()
			service.httpHandler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/info", nil))
			var identity map[string]any
			if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &identity) != nil {
				t.Fatalf("invalid LAN identity response: %d", response.Code)
			}
			checkCamera(identity)

			// The real print submission WebSocket also receives identity
			// before any status request. Discovery-only doesn't serve it.
			if tc.lan.DiscoveryOnly {
				return
			}
			server := httptest.NewServer(http.HandlerFunc(service.websocket))
			defer server.Close()
			conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), http.Header{
				"Origin": {"null"}, "User-Agent": {submissionAgent},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			identity = nil
			if err := conn.ReadJSON(&identity); err != nil {
				t.Fatal(err)
			}
			checkCamera(identity)
		})
	}
}

func TestLANReadOnlyRejectsMutations(t *testing.T) {
	service := &lanService{
		cfg: registration.Config{LAN: registration.LANConfig{ReadOnly: true}},
		backend: &moonraker{baseURL: "http://backend.example.test", client: &http.Client{
			Transport: downloadTransport(func(*http.Request) (*http.Response, error) {
				t.Fatal("read-only request called Moonraker")
				return nil, nil
			}),
		}},
	}
	response := httptest.NewRecorder()
	service.httpHandler().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/upload/sample.gcode", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("read-only upload returned HTTP %d", response.Code)
	}
	for _, params := range []map[string]json.RawMessage{
		{"pause": json.RawMessage("1")},
		{"opGcodeFile": json.RawMessage(`"deleteprt:/mnt/UDISK/printer_data/gcodes/sample.gcode"`)},
		{"deleteHistory": json.RawMessage(`["000001"]`)},
		{"ctrlVideoFiles": json.RawMessage(`{"cmd":"remove","printId":"","file":"sample.mp4"}`)},
		{"opGcodeFile": json.RawMessage(`"printprt:/mnt/UDISK/printer_data/gcodes/sample.gcode"`)},
	} {
		reply := service.request(context.Background(), lanRequest{Method: "set", Params: params}, &lanPrintMatch{})
		if failure, ok := reply["err"].(map[string]any); !ok || failure["errcode"] != 403 {
			t.Fatalf("read-only control returned %+v", reply)
		}
	}
}

func TestLANRejectsInvalidTimelapseRemoval(t *testing.T) {
	service := &lanService{cfg: registration.Config{
		Printer: registration.PrinterConfig{TimelapseRoot: "timelapse"},
	}}
	for _, body := range []string{
		`{"cmd":"remove","printId":"","file":"../other.mp4"}`,
		`{"cmd":"remove","printId":"","file":"fixture.gcode"}`,
		`{"cmd":"remove","printId":"cloud-id","file":"fixture.mp4"}`,
		`{"cmd":"upload","printId":"","file":"fixture.mp4"}`,
	} {
		reply := service.request(context.Background(), lanRequest{Method: "set", Params: map[string]json.RawMessage{
			"ctrlVideoFiles": json.RawMessage(body),
		}}, &lanPrintMatch{})
		if failure, ok := reply["err"].(map[string]any); !ok || failure["errcode"] != 400 {
			t.Fatalf("invalid removal %s returned %+v", body, reply)
		}
	}
}

func TestLANTimelapseRemovalWaitsForCloudUpload(t *testing.T) {
	const root = "timelapse"
	clip := gcodeFile{Path: "fixture.mp4", Size: 1024, Modified: 1700000000, Permissions: "rw"}
	var removed atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/server/files/list":
			files := []gcodeFile{}
			if !removed.Load() {
				files = append(files, clip)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": files})
		case r.Method == http.MethodDelete && r.URL.Path == "/server/files/timelapse/fixture.mp4":
			removed.Store(true)
			_, _ = io.WriteString(w, `{"result":{"action":"delete_file","item":{"root":"timelapse","path":"fixture.mp4"}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	backend.timelapseUploader = &timelapseUploads{activeClip: mediaRecordID(root, clip), done: done}
	service := &lanService{backend: backend, cfg: registration.Config{
		Printer: registration.PrinterConfig{TimelapseRoot: root},
	}}
	request := lanRequest{Method: "set", Params: map[string]json.RawMessage{
		"ctrlVideoFiles": json.RawMessage(`{"cmd":"remove","printId":"","file":"fixture.mp4"}`),
	}}
	reply := service.request(t.Context(), request, &lanPrintMatch{})
	if failure, ok := reply["err"].(map[string]any); !ok || failure["errcode"] != 409 || removed.Load() {
		t.Fatalf("deletion during upload returned %+v, removed=%v", reply, removed.Load())
	}
	close(done)
	reply = service.request(t.Context(), request, &lanPrintMatch{})
	if _, ok := reply["elapseVideoList"]; !ok || !removed.Load() {
		t.Fatalf("deletion after upload returned %+v, removed=%v", reply, removed.Load())
	}
}

func TestLANFanSwitchesAndSpeedFollowReadbacks(t *testing.T) {
	frame := lanStatus(map[string]any{
		"modelFanPct": 49, "caseFanPct": 0, "auxiliaryFanPct": 15, "fan": 0,
	}, map[string]int{"curFeedratePct": 100}, nil)
	for key, expected := range map[string]int{
		"fan": 1, "modelFanPct": 49, "fanCase": 0, "caseFanPct": 0,
		"fanAuxiliary": 1, "auxiliaryFanPct": 15, "curFeedratePct": 100,
	} {
		if frame[key] != expected {
			t.Errorf("%s = %v, want %d", key, frame[key], expected)
		}
	}
}

func TestLANEmptyCFSSlotHasDetailViewFields(t *testing.T) {
	slot := map[string]any{"id": 3}
	wire := map[string]any{"materialBoxs": []map[string]any{
		{"id": 1, "type": 0, "materials": []map[string]any{slot}},
	}}
	boxes := lanCFSDetails(wire, nil)["materialBoxs"].([]map[string]any)
	material := boxes[0]["materials"].([]map[string]any)[0]
	if material["color"] != "" || material["type"] != "" || material["percent"] != 0 {
		t.Fatalf("invalid empty-slot detail fields: %#v", material)
	}
	if _, ok := slot["color"]; ok {
		t.Fatal("LAN formatting mutated the shared inventory")
	}
}

func TestLANShowsLoadedFilament(t *testing.T) {
	for _, check := range []struct {
		name    string
		loaded  int
		wantBox int
	}{
		{"CFS slot", 0, 0},
		{"external spool", 16, 1},
		{"no loaded filament", -1, -1},
	} {
		t.Run(check.name, func(t *testing.T) {
			refill := false
			native := nativeCFS{
				Version: 1, Revision: 6, DataReady: true, DriverReady: true,
				Refill: &refill, LoadedSlot: &check.loaded,
				Boxes: []nativeCFSBox{{Address: 1, Online: true, Slots: []int{0, 1, 2, 3}}},
			}
			for _, index := range []int{0, 1, 2, 3, 16} {
				native.Slots = append(native.Slots, nativeCFSSlot{Index: &index, External: index == 16})
			}
			inventory, err := native.inventory("", false)
			if err != nil {
				t.Fatal(err)
			}
			inventory["boxsInfo"] = native.legacyBoxes(inventory["cfsList"].([]map[string]any))
			wire := lanStatus(inventory, nil, nil)["boxsInfo"].(map[string]any)
			boxes := wire["materialBoxs"].([]map[string]any)
			for i, box := range boxes {
				for j, slot := range box["materials"].([]map[string]any) {
					want := 0
					if i == check.wantBox && j == 0 {
						want = 1
					}
					if slot["selected"] != want {
						t.Fatalf("box %d slot %d selected = %v, want %d", i, j, slot["selected"], want)
					}
				}
			}
		})
	}
}

func TestLANCFSSwatchPreservesKnownRemainingAmount(t *testing.T) {
	for _, check := range []struct {
		name  string
		input map[string]any
		want  int
	}{
		{"configured color", map[string]any{"color": "#FF0000"}, 100},
		{"known remaining", map[string]any{"color": "#FF0000", "percent": 45}, 45},
		{"known depleted", map[string]any{"color": "#FF0000", "percent": 0}, 0},
		{"unknown color", map[string]any{}, 0},
	} {
		t.Run(check.name, func(t *testing.T) {
			addLANMaterialDetails(check.input, nil)
			if got := check.input["percent"]; got != check.want {
				t.Errorf("swatch size input = %v, want %d", got, check.want)
			}
		})
	}
}

func TestLANHeaterLimitsAndCFSConfiguration(t *testing.T) {
	service := &lanService{limits: map[string]backendLimits{
		"extruder": {MaxTemp: 300}, "heater_bed": {MaxTemp: 120},
		"heater_generic chamber_heater": {MaxTemp: 60},
	}}
	service.recordStatus("heater_generic chamber_heater", map[string]any{"autoRefill": 1}, nil, nil)
	for field, want := range map[string]int{"maxNozzleTemp": 300, "maxBedTemp": 120, "maxBoxTemp": 60} {
		if service.status[field] != want {
			t.Errorf("%s = %v, want %d", field, service.status[field], want)
		}
	}
	config, _ := service.status["boxConfig"].(map[string]int)
	if config["autoRefill"] != 1 {
		t.Fatalf("CFS configuration = %v", config)
	}

	operatingLimit := 55.0
	service.limits["k2_print_warmup"] = backendLimits{MaxChamberTarget: &operatingLimit}
	service.recordStatus("heater_generic chamber_heater", nil, nil, nil)
	if service.status["maxBoxTemp"] != 55 {
		t.Fatalf("LAN chamber limit = %v, want 55", service.status["maxBoxTemp"])
	}
}

func TestLANDiscoveryReply(t *testing.T) {
	query := dnsmessage.Message{Questions: []dnsmessage.Question{{
		Name: lanDNSService, Type: dnsmessage.TypePTR, Class: dnsmessage.Class(0x8001),
	}}}
	packet, err := query.Pack()
	if err != nil {
		t.Fatal(err)
	}
	wire, ok := lanDiscoveryReply(packet)
	if !ok {
		t.Fatal("Creality Print discovery query received no answer")
	}
	var reply dnsmessage.Message
	if reply.Unpack(wire) != nil || !reply.Response || len(reply.Answers) != 1 ||
		reply.Answers[0].Header.Name != lanDNSService ||
		reply.Answers[0].Body.(*dnsmessage.PTRResource).PTR.String() != "_creality._tcp.local." {
		t.Fatalf("invalid discovery reply: %+v", reply)
	}
}

func TestLANAgainstPrinterEmulator(t *testing.T) {
	profiles := []struct{ backend, commands, cfs string }{
		{"k2-unlocked", "native-k2", "native-v1"},
		{"stock-k2", "stock-k2", "stock-t1"},
	}
	for _, profile := range profiles {
		t.Run(profile.backend, func(t *testing.T) {
			testLANAgainstPrinterEmulator(t, profile.backend, profile.commands, profile.cfs)
		})
	}
}

func testLANAgainstPrinterEmulator(t *testing.T, profile, commands, cfs string) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("Python 3 is required for the printer emulator")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-m", "development_tools.printer_emulator",
		"--port", "0", "--stage-seconds", "120", "--commands-profile", commands,
		"--cfs-schema", cfs, "--log-directory", t.TempDir())
	cmd.Dir = "../.."
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	var endpoint struct {
		URL string `json:"moonraker_url"`
	}
	if err := json.NewDecoder(output).Decode(&endpoint); err != nil {
		t.Fatal(err)
	}
	backend, err := newMoonraker(endpoint.URL)
	if err != nil {
		t.Fatal(err)
	}
	cfg := registration.Config{Printer: registration.PrinterConfig{
		Model: "K2 Plus", MAC: "020000000008", FirmwareVersion: "1.1.3.13", BackendProfile: profile, TimelapseRoot: "timelapse",
		Controls: registration.ControlConfig{BackendProfile: profile},
	}, LAN: registration.LANConfig{UploadDir: filepath.Join(t.TempDir(), "lan-staging")}}
	l := &lanService{ctx: ctx, cfg: cfg, backend: backend}
	backend.lan.Store(l)
	httpServer := httptest.NewServer(l.httpHandler())
	defer httpServer.Close()
	wsServer := httptest.NewServer(http.HandlerFunc(l.websocket))
	defer wsServer.Close()

	data, err := os.ReadFile("testdata/creality-print-lan.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture map[string]json.RawMessage
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	assertEqualJSON := func(expected []byte, actual []byte) {
		t.Helper()
		var expectedCompact, actualCompact bytes.Buffer
		if json.Compact(&expectedCompact, expected) != nil || json.Compact(&actualCompact, actual) != nil {
			t.Fatalf("invalid JSON: %s", actual)
		}
		var left, right any
		_ = json.Unmarshal(expectedCompact.Bytes(), &left)
		_ = json.Unmarshal(actualCompact.Bytes(), &right)
		leftJSON, _ := json.Marshal(left)
		rightJSON, _ := json.Marshal(right)
		if !bytes.Equal(leftJSON, rightJSON) {
			t.Fatalf("expected %s, got %s", leftJSON, rightJSON)
		}
	}
	fetch := func(suffix string, status int) []byte {
		t.Helper()
		resp, err := httpServer.Client().Get(httpServer.URL + suffix)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status {
			t.Fatalf("%s returned %d, %v", suffix, resp.StatusCode, err)
		}
		return data
	}
	assertEqualJSON(fixture["info"], fetch("/info", 200))
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	read := func() []byte {
		t.Helper()
		_ = conn.SetReadDeadline(time.Now().Add(8 * time.Second))
		_, reply, err := conn.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		return reply
	}
	send := func(name string) {
		t.Helper()
		if err := conn.WriteMessage(websocket.TextMessage, fixture[name]); err != nil {
			t.Fatal(err)
		}
	}
	assertEqualJSON(fixture["info"], read())
	send("cfs")
	if reply := read(); !bytes.Contains(reply, []byte("materialBoxs")) {
		t.Fatalf("CFS inventory missing: %s", reply)
	}
	// The next reply must be the command error, even after a CFS request.
	send("unsupported")
	assertEqualJSON(fixture["unsupportedReply"], read())
	send("init")
	idle := read()
	for _, key := range []string{`"autohome":"X:0 Y:0 Z:0"`, `"deviceState":0`, `"nozzleTemp":`, `"targetBedTemp0":`, `"modelFanPct":`, `"lightSw":`, `"boxsInfo":`} {
		if !bytes.Contains(idle, []byte(key)) {
			t.Fatalf("idle status missing %s: %s", key, idle)
		}
	}
	if catalog := read(); !bytes.Contains(catalog, []byte(`"thumbnail":"/downloads/thumbnail/lan-Zml4dHVyZV9jdWJlLmdjb2Rl.png"`)) {
		t.Fatalf("local G-code catalog missing thumbnail: %s", catalog)
	}
	if thumbnail := fetch("/downloads/humbnail/lan-Zml4dHVyZV9jdWJlLmdjb2Rl.png", 200); !bytes.HasPrefix(thumbnail, []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatal("invalid LAN thumbnail")
	}
	send("timelapseCatalog")
	catalog := read()
	if !bytes.Contains(catalog, []byte(`"video":"fixture_timelapse.mp4"`)) ||
		!bytes.Contains(catalog, []byte(`"videoname":"fixture_timelapse.mp4"`)) ||
		!bytes.Contains(catalog, []byte(`"size":45570`)) {
		t.Fatalf("timelapse catalog missing video metadata: %s", catalog)
	}
	if thumbnail := fetch("/downloads/humbnail/fixture_cube.png", 200); !bytes.HasPrefix(thumbnail, []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatal("invalid LAN timelapse thumbnail")
	}
	cloud := &rpcDispatcher{backend: backend, cfg: cfg}
	cloud.cfg.Printer.MediaBaseURL = httpServer.URL
	cloudCatalog := func() []byte {
		return cloud.timelapsePage(ctx, map[string]json.RawMessage{
			"getElapseInfor": json.RawMessage("1"), "pageNo": json.RawMessage("1"),
		})
	}
	if reply := cloudCatalog(); !bytes.Contains(reply, []byte(`"totalPrint":1`)) {
		t.Fatalf("Cloud timelapse catalog did not contain the LAN clip: %s", reply)
	}
	send("deleteTimelapse")
	assertEqualJSON([]byte(`{"elapseVideoList":[]}`), read())
	if reply := cloudCatalog(); !bytes.Contains(reply, []byte(`"totalPrint":0`)) {
		t.Fatalf("Cloud timelapse catalog still contains the deleted clip: %s", reply)
	}
	send("timelapseCatalog")
	assertEqualJSON([]byte(`{"elapseVideoList":[]}`), read())
	fetch("/downloads/video/fixture_timelapse.mp4", http.StatusNotFound)
	expectControl := func(name, want string) []byte {
		t.Helper()
		send(name)
		for range 5 {
			reply := read()
			if bytes.Contains(reply, []byte(want)) {
				return reply
			}
			if bytes.Contains(reply, []byte(`"err"`)) {
				t.Fatalf("%s rejected: %s", name, reply)
			}
		}
		t.Fatalf("%s did not update %s", name, want)
		return nil
	}
	expectControl("invalidHeat", `"errcode":400`)
	expectControl("heatNozzle", `"targetNozzleTemp":205`)
	expectControl("heatBed", `"targetBedTemp0":60`)
	expectControl("heatChamber", `"targetBoxTemp":40`)
	expectControl("light", `"lightSw":1`)
	expectControl("home", `"autohome":"X:1 Y:1 Z:0"`)
	expectControl("move", `"curPosition":"X:10.00 Y:0.00`)
	expectControl("homeZ", `"autohome":"X:1 Y:1 Z:1"`)
	expectControl("deleteMissingHistory", `"errcode":400`)
	expectControl("history", `"id":"000002"`)
	reply := expectControl("deleteHistory", `"id":"000001"`)
	if bytes.Contains(reply, []byte(`"id":"000002"`)) {
		t.Fatalf("history still contains the removed job: %s", reply)
	}
	reply = expectControl("deleteGcode", `"retGcodeFileInfo2"`)
	if bytes.Contains(reply, []byte(`fixture_benchy.gcode`)) ||
		!bytes.Contains(reply, []byte(`fixture_cube.gcode`)) {
		t.Fatalf("unexpected catalog after G-code removal: %s", reply)
	}
	expectControl("history", `"id":"000001"`)
	if profile == "k2-unlocked" {
		expectControl("editMaterial", "#01234AB")
		if reply := expectControl("refreshRFID", `"cmd":"refreshBox"`); !bytes.Contains(reply, []byte(`"code":0`)) {
			t.Fatalf("RFID refresh did not complete: %s", reply)
		}
		expectControl("retractFilament", `"feedState":11`)
		for _, outcome := range []struct {
			command, phase, indicator string
		}{
			{"", `"feedState":0`, "The selected slot is no longer loaded"},
			{"loadFilament", `"feedState":1`, ""},
			{"", `"feedState":3`, `"materialDetector1":0`},
			{"retractFilament", `"feedState":11`, ""},
			{"", `"feedState":14`, `"materialDetector1":1`},
		} {
			if outcome.command != "" {
				expectControl(outcome.command, outcome.phase)
				continue
			}
			for {
				reply := read()
				if bytes.Contains(reply, []byte(outcome.phase)) {
					if !bytes.Contains(reply, []byte(outcome.indicator)) {
						t.Fatalf("unexpected filament result: %s", reply)
					}
					break
				}
			}
		}
	} else {
		if reply := expectControl("refreshRFID", `"cmd":"refreshBox"`); !bytes.Contains(reply, []byte(`"code":-1`)) {
			t.Fatalf("rejected RFID refresh did not clear the scanner: %s", reply)
		}
		expectControl("loadFilament", `"feedState":1`)
		reply := read()
		if !bytes.Contains(reply, []byte(`"errcode":400`)) || !bytes.Contains(reply, []byte(`"feedState":0`)) {
			t.Fatalf("rejected filament request left the spinner active: %s", reply)
		}
	}
	backend.storage = testTransferStorage(t, cfg.LAN.UploadDir)
	upload := func(filename, partName string, status int, complete bool, agent, want string) {
		t.Helper()
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		part, err := form.CreateFormFile("file", partName)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(part, "; synthetic upload fixture\nG28\n")
		if complete {
			_ = form.Close()
		}
		req, err := http.NewRequest(http.MethodPost, httpServer.URL+"/upload/"+filename, &body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", form.FormDataContentType())
		req.Header.Set("User-Agent", agent)
		resp, err := httpServer.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		reply, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != status || status == 200 && string(reply) != want {
			t.Fatalf("upload returned %d: %s", resp.StatusCode, reply)
		}
		if partName == filename {
			entries, err := os.ReadDir(cfg.LAN.UploadDir)
			if err != nil || len(entries) != 1 || entries[0].Name() != ".bridge-transfer.lock" {
				t.Fatalf("upload staging after HTTP %d: %v (%v)", status, entries, err)
			}
		}
	}
	upload("fixture-upload.gcode", "mismatch.gcode", 400, true, "CrealityPrint/7.3.4.6465", "")
	upload("fixture-upload.gcode", "fixture-upload.gcode", 400, false, "CrealityPrint/7.3.4.6465", "")
	upload("orca.gcode", "orca.gcode", 200, true, "OrcaSlicer/2.5.5", "OK")
	upload("fixture-upload.gcode", "fixture-upload.gcode", 200, true, "CrealityPrint/7.3.4.6465", `{"code":0,"message":"OK"}`)
	for _, transition := range []struct{ command, state string }{
		{"start", `"state":1`}, {"pause", `"state":5`},
		{"resume", `"state":1`}, {"cancel", `"state":4`},
	} {
		send(transition.command)
		if frame := read(); !bytes.Contains(frame, []byte(transition.state)) {
			t.Fatalf("%s produced %s, want %s", transition.command, frame, transition.state)
		}
		if transition.command == "start" || transition.command == "pause" {
			expectControl("move", `"errcode":400`)
			expectControl("deleteActiveGcode", `"errcode":403`)
		}
	}
	send("space")
	var space struct{ SpaceInfo struct{ CanUseSize *int64 } }
	if err := json.Unmarshal(read(), &space); err != nil || space.SpaceInfo.CanUseSize == nil || *space.SpaceInfo.CanUseSize < 0 || *space.SpaceInfo.CanUseSize > 512 {
		t.Fatalf("invalid LAN spaceInfo: %+v, %v", space, err)
	}
	_ = cmd.Process.Kill()
	l.requestStatusRefresh(false)
	assertEqualJSON(fixture["unavailable"], read())
	upload("fixture-upload.gcode", "fixture-upload.gcode", 502, true, "CrealityPrint/7.3.4.6465", "")
}

func TestLANViewersShareStatusNotifications(t *testing.T) {
	service := &lanService{cloud: true, cloudRefresh: make(chan struct{}, 1)}
	ctx := context.Background()
	_, before, viewerA := service.sampleAndWatch(ctx)
	_, _, viewerB := service.sampleAndWatch(ctx)
	if viewerA != viewerB {
		t.Fatal("viewers did not share the update notification")
	}
	service.requestStatusRefresh(true)
	select {
	case <-service.cloudRefresh:
	default:
		t.Fatal("CFS request did not wake Cloud-owned status polling")
	}
	if sample := service.statusInterval(4 * time.Second); sample != time.Second {
		t.Fatalf("CFS status interval = %v", sample)
	}
	_, during, next := service.sampleAndWatch(ctx)
	if during != before {
		t.Fatal("a refresh request was reported as a new snapshot")
	}
	service.mu.Lock()
	service.recordStatus("", map[string]any{"feedState": 11}, nil, nil)
	service.mu.Unlock()
	select {
	case <-next:
	default:
		t.Fatal("the new snapshot did not wake LAN viewers")
	}
	status, revision, _ := service.sampleAndWatch(ctx)
	if revision != before+1 || status["feedState"] != 11 {
		t.Fatalf("got revision %d and feed state %v", revision, status["feedState"])
	}
	service.mu.Lock()
	service.fastUntil = time.Now().Add(-time.Second)
	service.mu.Unlock()
	if sample := service.statusInterval(4 * time.Second); sample != 4*time.Second {
		t.Fatalf("normal status interval = %v", sample)
	}
}
