package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func TestOpenKlipperCFSReadOnly(t *testing.T) {
	const body = `{"result":{"status":{
		"webhooks":{"state":"ready"},
		"print_stats":{"state":"standby","filename":"","print_duration":0},
		"virtual_sdcard":{"progress":0},
		"extruder":{"temperature":24,"target":0},"heater_bed":{"temperature":25,"target":0},
		"k2_cfs":{"fitted":true,"online":true,"temperature":21,"humidity":23,"active_slot":"A"},
		"hark_cfs_slots":{"slots":{"A":{"loaded":true,"type":"PLA","min_temp":190,"color":"FF0000"},
			"B":{"loaded":false},"C":{"loaded":false},"D":{"loaded":false},"E":{"type":"PETG"}}}
	}}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/printer/objects/query" ||
			r.URL.Query().Get("hark_cfs_slots") != "slots" || r.URL.Query().Get("k2_cfs") != openCFSFields {
			t.Error("unexpected OpenKlipper backend request")
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, body)
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	controls := registration.ControlConfig{PeripheralProfile: "native-k2"}
	probe := controls
	probe.NativeCFS = true
	attrs, _, err := snapshot(ctx, backend, "", probe)
	if err != nil || attrs["cfsConnect"] != 1 || attrs["autoRefill"] != nil || attrs["boxsInfo"] == nil {
		t.Fatalf("unexpected OpenKlipper status: %v, %v", attrs, err)
	}
	boxes := attrs["cfsList"].([]map[string]any)
	if len(boxes) != 1 || boxes[0]["humidity"] != 23 || attrs["rackFilament"].(map[string]any)["cId"] != "R1A" {
		t.Fatalf("unexpected OpenKlipper inventory: %v", attrs)
	}
	d := rpcDispatcher{backend: backend, cfg: registration.Config{Printer: registration.PrinterConfig{Controls: controls}}}
	for i, tc := range []struct {
		request string
		want    string
	}{
		{`{"method":"get","params":{"cfsList":1}}`, "cfsList"},
		{`{"method":"get","params":{"cId":"T1A"}}`, "nozzleTempMin"},
	} {
		topic := requestPrefix + strconv.Itoa(i+1)
		_, reply, _ := d.dispatch(ctx, topic, false, []byte(tc.request))
		var fields map[string]json.RawMessage
		if json.Unmarshal(reply, &fields) != nil || fields[tc.want] == nil || string(fields["code"]) != "0" {
			t.Fatalf("unexpected response: %s", reply)
		}
	}
	_, reply, _ := d.dispatch(ctx, requestPrefix+"3", false, []byte(`{"method":"set","params":{"feed":1,"cId":"T1A"}}`))
	if string(reply) != string(controlReply(false)) {
		t.Fatalf("unexpected OpenKlipper write response: %s", reply)
	}
}
