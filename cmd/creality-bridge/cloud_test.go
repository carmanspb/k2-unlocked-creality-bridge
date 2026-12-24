package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
	"github.com/eclipse/paho.mqtt.golang/packets"
	"github.com/gorilla/websocket"
)

func TestCloudSessionCorrelatesAndDeduplicatesMQTTRequests(t *testing.T) {
	testCloudSession(t, "", false, false)
}

func TestCloudSessionRejectsMissingSubscription(t *testing.T) {
	for _, topic := range []string{attributesTopic, attributesTopic + "/response/+", requestPrefix + "+", responsePrefix + "+"} {
		t.Run(topic, func(t *testing.T) {
			testCloudSession(t, topic, false, false)
		})
	}
}

func TestCloudSessionRejectsOversizedIngress(t *testing.T) {
	testCloudSession(t, "", true, false)
}

func TestCloudSessionPreservesLegacyOverrideLimits(t *testing.T) {
	testCloudSession(t, "", false, true)
}

func testCloudSession(t *testing.T, rejectedTopic string, oversized, legacyLimits bool) {
	t.Helper()
	var pauses atomic.Int32
	var ready, invalidateNextSnapshot, nextPrint atomic.Bool
	var offlineSnapshots, statusQueries atomic.Int32
	const hostedImage = "https://fixture.oss-cn-shanghai.aliyuncs.com/fixture.png"
	fixtureBytes, err := os.ReadFile("../../docs/creality-cloud/fixtures/tk-pc-cfs-inventory.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Backend struct {
			Result struct{ Status map[string]json.RawMessage }
		}
		Steps []struct{ Body json.RawMessage }
	}
	if err := json.Unmarshal(fixtureBytes, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Steps) != 2 || len(fixture.Backend.Result.Status["box"]) == 0 {
		t.Fatal("incomplete CFS replay fixture")
	}
	box := fixture.Backend.Result.Status["box"]
	var nozzleTemperature, nozzleTarget, overrideCommands, chamberCommands atomic.Int32
	nozzleTemperature.Store(24)
	moonrakerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/printer/objects/query":
			if r.URL.Query().Has("print_stats") {
				statusQueries.Add(1)
			}
			if !ready.Load() {
				offlineSnapshots.Add(1)
				if invalidateNextSnapshot.Swap(false) {
					fmt.Fprint(w, `{"result":{}}`)
				} else {
					http.Error(w, "backend unavailable", http.StatusServiceUnavailable)
				}
			} else if r.URL.Query().Has("configfile") {
				macro := `"gcode_macro _k2_override_limits":{"variable_max_speed_percent":130,"variable_max_flow_percent":110},`
				if legacyLimits {
					macro = ""
				}
				fmt.Fprintf(w, `{"result":{"status":{"webhooks":{"state":"ready"},"configfile":{"settings":{
					"extruder":{"max_temp":350},"heater_bed":{"max_temp":120},%s
					"ptc_power_limiter":{"chamber":"heater_generic test_chamber"},"heater_generic test_chamber":{"max_temp":80},
					"k2_print_warmup":{"max_chamber_target":55}}}}}}`, macro)
			} else if r.URL.Query().Get("box") == nativeCFSFields {
				fmt.Fprintf(w, `{"result":{"status":{"box":%s}}}`, box)
			} else {
				filename := "fixture.gcode"
				if nextPrint.Load() {
					filename = "without-thumbnail.gcode"
				}
				fmt.Fprintf(w, `{"result":{"status":{"webhooks":{"state":"ready"},"print_stats":{
					"state":"printing","filename":%q,"print_duration":0},"virtual_sdcard":{"progress":0},
					"extruder":{"temperature":%d,"target":%d},"heater_bed":{"temperature":25,"target":0},"heater_generic test_chamber":{"temperature":37,"target":40},"box":%s}}}`,
					filename, nozzleTemperature.Load(), nozzleTarget.Load(), box)
			}
		case "/server/files/metadata":
			switch r.URL.Query().Get("filename") {
			case "fixture.gcode":
				fmt.Fprint(w, `{"result":{"filename":"fixture.gcode","size":64,"modified":10,"thumbnails":[{"relative_path":".thumbs/fixture.png","width":128,"height":128,"size":128}]}}`)
			case "without-thumbnail.gcode":
				fmt.Fprint(w, `{"result":{"filename":"without-thumbnail.gcode","size":75,"modified":20}}`)
			default:
				t.Error("unexpected job thumbnail lookup")
				http.NotFound(w, r)
			}
		case "/server/files/list":
			fmt.Fprint(w, `{"result":[{"path":"fixture.gcode","size":64,"modified":10,"permissions":"r"}]}`)
		case "/printer/gcode/script":
			var payload struct{ Script string }
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Error(err)
			}
			switch payload.Script {
			case "M220 S130", "M221 S110":
				overrideCommands.Add(1)
			case "SET_HEATER_TEMPERATURE HEATER=test_chamber TARGET=55":
				chamberCommands.Add(1)
			default:
				t.Error("unexpected command reaching Moonraker")
			}
			fmt.Fprint(w, `{"result":"ok"}`)
		case "/printer/print/pause":
			pauses.Add(1)
			fmt.Fprint(w, `{"result":"ok"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer moonrakerServer.Close()
	backend, err := newMoonraker(moonrakerServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	listener.SetDeadline(time.Now().Add(10 * time.Second))
	ctx, cancel := context.WithTimeout(context.Background(), 14*time.Second)
	defer cancel()
	cfg := registration.Config{Printer: registration.PrinterConfig{Model: "K2 Plus", MAC: "02a0000000bc", FirmwareVersion: "1.1.8.0", MediaPort: 17128, CameraPort: 1984, IP: "192.0.2.55"}}
	cfg.Cloud.FilePreviews = true
	if legacyLimits {
		cfg.Printer.Controls.MaxSpeedPercent = 130
		cfg.Printer.Controls.MaxFlowPercent = 110
	}
	var lanServer *httptest.Server
	if rejectedTopic == "" && !oversized && !legacyLimits {
		backend.lan.Store(&lanService{ctx: ctx, cfg: cfg, backend: backend})
		lanServer = httptest.NewServer(http.HandlerFunc(backend.lan.Load().websocket))
		defer lanServer.Close()
	}
	connectLAN := func() *websocket.Conn {
		t.Helper()
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(lanServer.URL, "http"), nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, _, err := conn.ReadMessage(); err != nil {
			t.Fatal(err)
		}
		if err := conn.WriteJSON(lanRequest{Method: "get", Params: map[string]json.RawMessage{"reqGcodeFile": json.RawMessage("1")}}); err != nil {
			t.Fatal(err)
		}
		return conn
	}
	assertLAN := func(conn *websocket.Conn, expected string) {
		t.Helper()
		for {
			_, frame, err := conn.ReadMessage()
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(frame), expected) {
				return
			}
		}
	}
	dispatcher := &rpcDispatcher{cfg: cfg, backend: backend, video: newCloudVideo("global", ""), completed: make(map[string]rpcReply)}
	previewID := mediaRecordID("gcodes", gcodeFile{Path: "fixture.gcode", Size: 64, Modified: 10})
	dispatcher.uploader = &timelapseUploads{previews: map[string]cloudPreview{previewID: {URL: hostedImage}}}
	// Seed a completed request from the previous transport.
	// The TK catalog belongs to the bridge session across broker reconnects.
	catalog := make([]gcodeFile, 6)
	catalog[5] = gcodeFile{Path: "fixture.gcode", Permissions: "r"}
	dispatcher.storeCatalog(0, catalog)
	pauseRequest := []byte(`{"method":"set","params":{"pause":1}}`)
	dispatcher.remember("43", rpcReply{fingerprint: sha256.Sum256(pauseRequest), body: controlReply(true)})
	dispatcher.transfers = newCloudTransfers([]string{"files.example.test"}, backend, nil)
	defer dispatcher.transfers.close()
	done := make(chan error, 1)
	go func() {
		var readyAt time.Time
		done <- cloudSession(ctx, cfg, backend, "tcp://"+listener.Addr().String(),
			"fixture-token", dispatcher, slog.New(slog.NewTextHandler(io.Discard, nil)), 500*time.Millisecond, &readyAt)
	}()

	conn, err := listener.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(14 * time.Second))
	read := func() packets.ControlPacket {
		t.Helper()
		packet, err := packets.ReadPacket(conn)
		if err != nil {
			t.Fatal(err)
		}
		return packet
	}
	send := func(packet packets.ControlPacket) {
		t.Helper()
		if err := packet.Write(conn); err != nil {
			t.Fatal(err)
		}
	}
	connect, ok := read().(*packets.ConnectPacket)
	if !ok || connect.Username != "fixture-token" || !connect.CleanSession {
		t.Fatal("unexpected MQTT session setup")
	}
	send(packets.NewControlPacket(packets.Connack))

	topics := []string{attributesTopic, attributesTopic + "/response/+", requestPrefix + "+", responsePrefix + "+"}
	acks := make([]*packets.SubackPacket, 0, len(topics))
	for i, topic := range topics {
		subscribe, ok := read().(*packets.SubscribePacket)
		if !ok || len(subscribe.Topics) != 1 || subscribe.Topics[0] != topic ||
			len(subscribe.Qoss) != 1 || subscribe.Qoss[0] != 1 {
			t.Fatalf("expected individual QoS 1 subscription to %s", topic)
		}
		ack := packets.NewControlPacket(packets.Suback).(*packets.SubackPacket)
		ack.MessageID = subscribe.MessageID
		ack.ReturnCodes = []byte{byte(i % 2)}
		if topic == rejectedTopic {
			ack.ReturnCodes[0] = 0x80
		}
		acks = append(acks, ack)
	}
	if got := offlineSnapshots.Load(); got != 0 {
		t.Fatalf("Moonraker queried before MQTT subscriptions were acknowledged: %d", got)
	}
	for _, ack := range acks {
		send(ack)
	}
	if rejectedTopic != "" {
		select {
		case err := <-done:
			if err == nil || err.Error() != "Creality Cloud rejected a required MQTT subscription" {
				t.Fatalf("unexpected rejected subscription result: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("session stayed connected after a subscription was rejected")
		}
		if got := offlineSnapshots.Load(); got != 0 {
			t.Fatalf("Moonraker queried after an MQTT subscription was rejected: %d", got)
		}
		return
	}
	sendRequest := func(packetID uint16, requestID, body string) {
		request := packets.NewControlPacket(packets.Publish).(*packets.PublishPacket)
		request.Qos, request.MessageID, request.TopicName = 1, packetID, requestPrefix+requestID
		request.Payload = []byte(body)
		send(request)
	}
	readPublication := func() *packets.PublishPacket {
		t.Helper()
		for {
			switch packet := read().(type) {
			case *packets.PublishPacket:
				ack := packets.NewControlPacket(packets.Puback).(*packets.PubackPacket)
				ack.MessageID = packet.MessageID
				send(ack)
				return packet
			case *packets.PubackPacket:
			default:
				t.Fatalf("unexpected MQTT packet: %T", packet)
			}
		}
	}
	initial := readPublication()
	// The initial declaration advertises video before signaling connects.
	// Heater limits arrive once Moonraker is ready.
	const offline = `{"camera":1,"connect":0,"darkUpgrade":0,"deviceSn":"K2U-02A0000000BC","enableAITest":0,"enableFaultStop":0,"factorySn":"K2U-02A0000000BC","features":"[]","firstFaultReminder":0,"hostname":"K2 Unlocked bridge","livestream":0,"mac":"02:A0:00:00:00:BC","macAddress":"02:A0:00:00:00:BC","machine_ptc_exist":0,"maxBoxTemp":0,"model":"F008","modelVersion":"1.1.8.0","netIP":"127.0.0.1:17128","printerVersion":"1.1.8.0","productionSn":"K2U-02A0000000BC","sn":"K2U-02A0000000BC","support3mf":0,"tag":"0.0.1","video":1}`
	if initial.TopicName != attributesTopic || string(initial.Payload) != offline {
		t.Fatalf("expected initial offline declaration, got %s %s", initial.TopicName, initial.Payload)
	}
	ready.Store(true)
	packet := readPublication()
	if packet.TopicName != telemetryTopic || string(packet.Payload) != `[{"bedTemp":25,"boxTemp":37,"nozzleTemp":24,"printJobTime":0,"printProgress":0}]` {
		t.Fatalf("expected telemetry before recovered attributes, got %s %s", packet.TopicName, packet.Payload)
	}
	packet = readPublication()
	var status struct {
		Connect                                         *int
		MaxNozzleTemp, MaxBedTemp, MaxBoxTemp, BoxTemp2 int
		ChamberHeater                                   int `json:"machine_ptc_exist"`
		Print, PrintFileImg                             string
		CFSConnect, CFSInsert, Multicolor               int
		CFSList                                         []struct{ PortList []json.RawMessage }
	}
	if packet.TopicName != attributesTopic || json.Unmarshal(packet.Payload, &status) != nil ||
		status.Connect == nil || *status.Connect != 1 || status.MaxNozzleTemp != 350 || status.MaxBedTemp != 120 || status.BoxTemp2 != 40 ||
		status.ChamberHeater != 1 || status.MaxBoxTemp != 55 ||
		status.Print != "fixture.gcode" || status.PrintFileImg != hostedImage ||
		status.CFSConnect != 1 || status.CFSInsert != 1 || status.Multicolor != 1 ||
		len(status.CFSList) != 1 || len(status.CFSList[0].PortList) != 4 {
		t.Fatalf("expected recovered attributes, got %s %s", packet.TopicName, packet.Payload)
	}

	if lanServer != nil {
		before := statusQueries.Load()
		lanConn := connectLAN()
		defer lanConn.Close()
		assertLAN(lanConn, `"nozzleTemp":24`)
		if statusQueries.Load() != before {
			t.Fatal("LAN made a separate status query while Cloud owned sampling")
		}
		// Closing a LAN viewer leaves the existing MQTT session running.
		lanConn.Close()
	}
	sendRequest(11, "45", string(fixture.Steps[0].Body))
	packet = readPublication()
	var inventory, expectedInventory any
	if packet.TopicName != responsePrefix+"45" ||
		json.Unmarshal(packet.Payload, &inventory) != nil ||
		json.Unmarshal(fixture.Steps[1].Body, &expectedInventory) != nil ||
		!reflect.DeepEqual(inventory, expectedInventory) {
		t.Fatalf("MQTT inventory did not match the reference: %s %s", packet.TopicName, packet.Payload)
	}

	for i, check := range []struct {
		params string
		ok     bool
	}{
		{`{"setFeedratePct":130}`, true},
		{`{"setFeedratePct":131}`, false},
		{`{"setFlowratePct":110}`, true},
		{`{"setFlowratePct":111}`, false},
		{`{"boxTemp2":55}`, true},
		{`{"boxTemp2":56}`, false},
	} {
		id := fmt.Sprint(46 + i)
		sendRequest(uint16(12+i), id, `{"method":"set","params":`+check.params+`}`)
		for {
			reply := readPublication()
			if reply.TopicName == responsePrefix+id {
				if string(reply.Payload) != string(controlReply(check.ok)) {
					t.Fatalf("unexpected override reply: %s", reply.Payload)
				}
				break
			}
		}
	}
	if overrideCommands.Load() != 2 || chamberCommands.Load() != 1 {
		t.Fatal("Moonraker did not receive exactly the overrides within its limits")
	}

	sendRequest(10, "40", `{"method":"get","params":{"reqGcodeFile":1}}`)
	for _, topic := range []string{attributesTopic, attributesTopic, responsePrefix + "40"} {
		page := readPublication()
		if page.TopicName != topic || !strings.Contains(string(page.Payload), "fixture.gcode") {
			t.Fatalf("reconnected session lost its next file page: %s %s", page.TopicName, page.Payload)
		}
	}

	sendRequest(1, "41", `{"method":"get","params":{"pFileList":1}}`)
	sawCatalog := false
	for {
		packet := readPublication()
		var payload struct {
			Code  *int
			Files []struct{ Name string } `json:"pFileList"`
		}
		if packet.TopicName != attributesTopic && packet.TopicName != responsePrefix+"41" {
			continue
		}
		if err := json.Unmarshal(packet.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		hasFixture := len(payload.Files) == 1 && payload.Files[0].Name == "fixture.gcode"
		if packet.TopicName == responsePrefix+"41" {
			if !sawCatalog || !hasFixture || payload.Code == nil || *payload.Code != 0 {
				t.Fatalf("catalog reply arrived without matching attributes: %s", packet.Payload)
			}
			break
		}
		if hasFixture {
			sawCatalog = true
		}
	}
	for index, requestID := range []string{"43", "42", "42"} {
		sendRequest(uint16(index+2), requestID, string(pauseRequest))
		for {
			packet := readPublication()
			if packet.TopicName == responsePrefix+requestID {
				if string(packet.Payload) != `{"code":0}` {
					t.Fatalf("unexpected RPC reply: %s", packet.Payload)
				}
				break
			}
		}
	}
	if calls := pauses.Load(); calls != 1 {
		t.Fatalf("Moonraker pause calls=%d, want 1", calls)
	}
	changeAt := time.Now()
	nozzleTemperature.Store(26)
	packet = readPublication()
	t.Logf("Moonraker fixture temperature change to MQTT broker receipt: %s", time.Since(changeAt).Round(time.Millisecond))
	if packet.TopicName != telemetryTopic || string(packet.Payload) != `[{"nozzleTemp":26}]` {
		t.Fatalf("expected only changed nozzle telemetry, got %s %s", packet.TopicName, packet.Payload)
	}

	nozzleTarget.Store(200)
	packet = readPublication()
	if packet.TopicName != attributesTopic || string(packet.Payload) != `{"nozzleTemp2":200}` {
		t.Fatalf("expected updated nozzle target attribute, got %s %s", packet.TopicName, packet.Payload)
	}

	nextPrint.Store(true)
	packet = readPublication()
	if packet.TopicName != attributesTopic || string(packet.Payload) != `{"print":"without-thumbnail.gcode","printFileImg":""}` {
		t.Fatalf("next job did not clear the previous job's preview: %s %s", packet.TopicName, packet.Payload)
	}

	before := offlineSnapshots.Load()
	invalidateNextSnapshot.Store(true)
	ready.Store(false)
	packet = readPublication()
	if packet.TopicName != attributesTopic || string(packet.Payload) != `{"connect":0,"machine_ptc_exist":0,"maxBoxTemp":0}` || offlineSnapshots.Load() != before+2 {
		t.Fatalf("expected only the disconnect delta, got %s %s", packet.TopicName, packet.Payload)
	}

	started := make(chan struct{})
	finished := make(chan struct{})
	dispatcher.transfers.client.Transport = downloadTransport(func(r *http.Request) (*http.Response, error) {
		close(started)
		defer close(finished)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	if !dispatcher.transfers.admit(ctx, "https://files.example.test/fixture.gcode", false, false, nil) {
		t.Fatal("transfer not admitted")
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("transfer did not start")
	}

	if oversized {
		sendRequest(5, "44", strings.Repeat("x", maxRPCBody+1))
	} else {
		conn.Close()
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("session returned no error after broker disconnect")
		}
	case <-ctx.Done():
		t.Fatal("session did not exit after broker disconnect")
	}
	select {
	case <-finished:
	default:
		t.Fatal("session returned before its download stopped")
	}
	if dispatcher.video.camera != "http://127.0.0.1:1984" {
		t.Fatalf("camera did not use the MQTT connection's local address: %s", dispatcher.video.camera)
	}
	if progress, available := dispatcher.transfers.downloadProgress(); available {
		t.Fatalf("disconnected session retained progress: %d", progress)
	}
	if lanServer != nil {
		before := statusQueries.Load()
		ready.Store(true)
		lanConn := connectLAN()
		defer lanConn.Close()
		assertLAN(lanConn, `"nozzleTemp":26`)
		if statusQueries.Load() != before+1 {
			t.Fatal("LAN did not take over status sampling after Cloud disconnected")
		}
	}
}

func TestCloudReconnectDelay(t *testing.T) {
	now := time.Unix(120, 0)
	delay := 5 * time.Second
	for _, expected := range []time.Duration{5, 10, 20, 30, 30} {
		wait, next := cloudReconnectDelay(delay, time.Time{}, now)
		if wait != expected*time.Second {
			t.Fatalf("reconnect delay = %s, want %s", wait, expected*time.Second)
		}
		delay = next
	}
	wait, _ := cloudReconnectDelay(delay, now.Add(-59*time.Second), now)
	if wait != 30*time.Second {
		t.Fatalf("short connection reset delay to %s", wait)
	}
	wait, next := cloudReconnectDelay(delay, now.Add(-time.Minute), now)
	if wait != 5*time.Second || next != 10*time.Second {
		t.Fatalf("stable connection reset delays to %s and %s", wait, next)
	}
}

func TestStatusPollCanWakeForAnAcceptedControl(t *testing.T) {
	refresh := make(chan struct{}, 1)
	refresh <- struct{}{}
	ctx, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if err := waitStatusPoll(ctx, refresh, time.Now().Add(-2*time.Second), 5*time.Second); err != nil {
		t.Fatalf("control readback did not wake the poll: %v", err)
	}
	if len(refresh) != 0 {
		t.Fatal("poll didn't consume the refresh")
	}

	refresh <- struct{}{}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := waitStatusPoll(ctx, refresh, time.Now(), 5*time.Second); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("burst request bypassed the minimum interval: %v", err)
	}
}

func TestJobStartTimingUsesMatchingHistoryOnce(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/server/history/list" || r.URL.Query().Get("limit") != "1" {
			t.Errorf("unexpected history request")
		}
		io.WriteString(w, `{"result":{"jobs":[{"status":"in_progress","filename":"job.gcode","start_time":100.75}]}}`)
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	var timing jobStartTiming
	now := time.Unix(200, 0)
	attrs := map[string]any{"print": "job.gcode", "state": 1}
	timing.add(context.Background(), backend, attrs, 3, now)
	attrs["state"] = 5
	timing.add(context.Background(), backend, attrs, 4, now.Add(time.Second))
	if attrs["printStartTime"] != int64(100) || requests.Load() != 1 {
		t.Fatalf("unexpected cached timing: %v (requests: %d)", attrs, requests.Load())
	}
	attrs["state"] = 0
	timing.add(context.Background(), backend, attrs, 0, now)
	attrs["print"], attrs["state"] = "different.gcode", 1
	timing.add(context.Background(), backend, attrs, 0, now)
	timing.add(context.Background(), backend, attrs, 1, now.Add(time.Second))
	if attrs["printStartTime"] != int64(0) || requests.Load() != 2 {
		t.Fatalf("unexpected timing from another job: %v (requests: %d)", attrs, requests.Load())
	}
}
