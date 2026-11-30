package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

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

func TestOpenKlipperSlotCacheUsesRevisionAndRefreshes(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Query().Get("hark_cfs_slots") != "revision,slots" {
			t.Error("refresh must fetch the revision and slots together")
		}
		io.WriteString(w, `{"result":{"status":{"hark_cfs_slots":{"revision":2,"slots":{"A":{"name":"Updated"}}}}}}`)
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, now := context.Background(), time.Now()
	var cache openSlotCache
	if cache.queryFields(now) != "revision,slots" {
		t.Fatal("initial query must fetch slots")
	}
	cache.resolve(ctx, backend, json.RawMessage(`{"revision":1,"slots":{"A":{"name":"Initial"}}}`), now)
	if cache.queryFields(now.Add(time.Second)) != "revision" {
		t.Fatal("steady-state query should ask only for the revision")
	}
	initial := cache.resolve(ctx, backend, json.RawMessage(`{"revision":1}`), now.Add(time.Second))
	if initial.Slots["A"].Name != "Initial" || requests.Load() != 0 {
		t.Fatal("unchanged revision should use the cached slots")
	}
	changed := cache.resolve(ctx, backend, json.RawMessage(`{"revision":2}`), now.Add(2*time.Second))
	if changed.Slots["A"].Name != "Updated" || requests.Load() != 1 {
		t.Fatal("a changed revision should refresh once")
	}
	if cache.queryFields(now.Add(32*time.Second)) != "revision,slots" {
		t.Fatal("periodic refresh should fetch the full slots")
	}
	cache.resolve(ctx, backend, json.RawMessage(`{"slots":{"A":{"name":"Legacy"}}}`), now)
	if cache.queryFields(now.Add(time.Second)) != "revision,slots" {
		t.Fatal("backends without revision should keep fetching the full slots")
	}
}

func TestOpenKlipperInventoryCacheTracksBothInputs(t *testing.T) {
	var cache openSlotCache
	now := time.Now()
	slot := openSlotProfiles{Slots: map[string]openCFSSlot{
		"A": {Name: "Initial"}, "B": {}, "C": {}, "D": {}, "E": {},
	}}
	controller := json.RawMessage(`{"fitted":true,"online":true,"humidity":23,"active_slot":"A"}`)
	cache.store(slot, now)
	inventory, _ := cache.wireInventory(controller, slot)
	ports := func(inventory map[string]any) []map[string]any {
		return inventory["cfsList"].([]map[string]any)[0]["portList"].([]map[string]any)
	}
	if ports(inventory)[0]["selected"] != true || ports(inventory)[0]["name"] != "Initial" {
		t.Fatalf("initial inventory: %v", inventory)
	}
	newSelection := json.RawMessage(`{"fitted":true,"online":true,"humidity":24,"active_slot":"B"}`)
	inventory, _ = cache.wireInventory(newSelection, slot)
	if ports(inventory)[0]["selected"] != false || ports(inventory)[1]["selected"] != true || inventory["cfsList"].([]map[string]any)[0]["humidity"] != 24 {
		t.Fatalf("controller change did not refresh the inventory: %v", inventory)
	}
	slot.Slots["A"] = openCFSSlot{Name: "Updated"}
	cache.store(slot, now)
	inventory, _ = cache.wireInventory(newSelection, slot)
	if ports(inventory)[0]["name"] != "Updated" {
		t.Fatalf("profile change did not refresh the inventory: %v", inventory)
	}
}

func BenchmarkOpenKlipperCFSInventory(b *testing.B) {
	profile := openSlotProfiles{Slots: map[string]openCFSSlot{
		"A": {Type: "PLA", Name: "Model", Color: "FF0000"}, "B": {Type: "PETG", Color: "112233"},
		"C": {}, "D": {}, "E": {Type: "PLA"},
	}}
	controller := []json.RawMessage{
		json.RawMessage(`{"fitted":true,"online":true,"humidity":23,"temperature":21,"active_slot":"A"}`),
		json.RawMessage(`{"fitted":true,"online":true,"humidity":24,"temperature":21,"active_slot":"B"}`),
	}
	for _, name := range []string{"rebuild", "cache"} {
		b.Run(name, func(b *testing.B) {
			var cache *openSlotCache
			if name == "cache" {
				cache = &openSlotCache{}
			}
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				// Ten status queries per controller change.
				inventory, _ := cache.wireInventory(controller[(i/10)%2], profile)
				if inventory == nil {
					b.Fatal("missing CFS inventory")
				}
			}
		})
	}
}
