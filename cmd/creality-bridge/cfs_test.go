package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

const nativeInventoryFixture = `{"result":{"status":{"box":{
	"api_version":1,"api_revision":6,"data_ready":true,"driver_ready":true,
	"loaded_slot":4,"runout_swap_enabled":true,
	"boxes":[{"address":1,"online":true,"slots":[0,1,2,3],"humidity_pct":45.5,"temp_c":24.125}],
	"slots":[{"index":1,"present":false},{"index":0,"present":true,"material":"PLA","color":"3366ff","rfid_percent":62,"brand":"Fixture maker","name":"Blue PLA"},
	         {"index":2,"present":true,"material":"PLA","color":"3366ff","rfid_percent":0.25},{"index":3,"present":false},{"index":4,"external":true,"present":true,"brand":"Fixture maker","name":"Rack PLA"}]
}}}}`

func TestNativeCFSInventoryAndSettingsRPC(t *testing.T) {
	queryCount, scriptCount := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/printer/objects/query":
			queryCount++
			if r.URL.Query().Get("box") != nativeCFSFields {
				t.Error("unexpected inventory query")
			}
			fmt.Fprint(w, nativeInventoryFixture)
		case "/printer/gcode/script":
			scriptCount++
			var req struct{ Script string }
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&req) != nil ||
				req.Script != "_BOX_SET_RUNOUT_SWAP ENABLE=0" {
				t.Error("unexpected refill command")
			}
			fmt.Fprint(w, `{"result":"ok"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	dispatcher := &rpcDispatcher{backend: backend, completed: make(map[string]rpcReply), cfg: registration.Config{
		Printer: registration.PrinterConfig{Controls: registration.ControlConfig{NativeCFS: true, CFSModel: "MF003"}},
	}}
	ctx := context.Background()
	for range 2 {
		topic, body, _ := dispatcher.dispatch(ctx, requestPrefix+"1", false, []byte(`{"method":"get","params":{"cfsList":1}}`))

		var data struct {
			Code         *int
			AutoRefill   int
			SameMaterial json.RawMessage `json:"same_material"`
			Result       struct {
				CFSList []struct {
					Humidity int
					Temp     float64 `json:"cfsTemp"`
					PortList []map[string]any
				}
				RackFilament map[string]any
			}
		}
		if topic != responsePrefix+"1" || json.Unmarshal(body, &data) != nil ||
			data.Code == nil || *data.Code != 0 || data.AutoRefill != 1 || len(data.Result.CFSList) != 1 ||
			string(data.SameMaterial) != `[["PLA","#FF3366FF",["T1A","T1C"],"PLA"]]` {
			t.Fatalf("unexpected RPC reply: %s", body)
		}
		box, rack := data.Result.CFSList[0], data.Result.RackFilament
		if box.Humidity != 45 || box.Temp != 24.12 || len(box.PortList) != 4 ||
			box.PortList[0]["cId"] != "T1A" || box.PortList[0]["filamentProgress"] != .62 || box.PortList[2]["filamentProgress"] != float64(0) ||
			box.PortList[0]["filamentsColor"] != "#FF3366FF" || box.PortList[0]["selected"] != false ||
			box.PortList[0]["cBrandName"] != "Fixture maker" || box.PortList[0]["name"] != "Blue PLA" ||
			rack["cBrandName"] != "Fixture maker" || rack["name"] != "Rack PLA" || rack["cId"] != "R1A" || rack["selected"] != true || rack["filamentProgress"] != nil {
			t.Fatalf("incorrect inventory mapping: %s", body)
		}
	}
	for range 2 {
		_, reply, _ := dispatcher.dispatch(ctx, requestPrefix+"2", false, []byte(`{"method":"set","params":{"autoRefill":0}}`))
		if string(reply) != `{"code":0}` {
			t.Fatalf("refill reply: %s", reply)
		}
	}
	if queryCount != 2 || scriptCount != 1 {
		t.Fatalf("queries=%d scripts=%d", queryCount, scriptCount)
	}
}

func TestNativeCFSSnapshotRejectsNotReady(t *testing.T) {
	refill := false
	box := nativeCFS{Version: 1, Revision: 6, DriverReady: true, Refill: &refill}
	if _, err := box.inventory("", false); err == nil {
		t.Fatal("accepted stale CFS inventory")
	}
	box.DataReady = true
	index := 0
	box.Slots = []nativeCFSSlot{{Index: &index, External: true, Present: &refill}}
	inventory, err := box.inventory("", false)
	if err != nil {
		t.Fatal(err)
	}
	rack := inventory["rackFilament"].(map[string]any)
	if _, present := rack["attach"]; present {
		t.Fatal("converted native holder presence to filament attachment")
	}
}

func TestNativeCFSInventoryOrdersBoxesByAddress(t *testing.T) {
	refill := false
	boxes := []nativeCFSBox{
		{Address: 2, Online: true, Slots: []int{4, 5, 6, 7}},
		{Address: 1, Online: true, Slots: []int{0, 1, 2, 3}},
	}
	status := nativeCFS{Version: 1, Revision: 6, DataReady: true, DriverReady: true, Refill: &refill, Boxes: boxes}
	for index := range 8 {
		status.Slots = append(status.Slots, nativeCFSSlot{Index: &index})
	}
	inventory, err := status.inventory("", false)
	if err != nil {
		t.Fatal(err)
	}
	ordered := inventory["cfsList"].([]map[string]any)
	if len(ordered) != 2 || ordered[0]["portList"].([]map[string]any)[0]["cId"] != "T1A" ||
		ordered[1]["portList"].([]map[string]any)[0]["cId"] != "T2A" {
		t.Fatalf("unexpected box order: %+v", ordered)
	}
}

func TestExternalSpoolPreservesExplicitAttachment(t *testing.T) {
	index, attached, progress := 4, false, 0.805
	var slot nativeCFSSlot
	if err := json.Unmarshal([]byte(`{"external":true,"material":"PLA","color":"3366FF","cloud_compatibility":{"rfidState":1,"editStatus":1}}`), &slot); err != nil {
		t.Fatal(err)
	}
	slot.Index = &index
	slot.Compatibility.Attach = &attached
	slot.Compatibility.Progress = &progress
	inventory, err := (nativeCFS{
		Version: 1, Revision: 6, DataReady: true, DriverReady: true,
		Refill: &attached, LoadedSlot: &index, Slots: []nativeCFSSlot{slot},
	}).inventory("MF003", false)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(inventory["rackFilament"])
	const expected = `{"attach":false,"cId":"R1A","editStatus":1,"filamentProgress":0.81,"filamentType":"PLA","filamentsColor":"#FF3366FF","rfid":"","rfidState":1,"selected":true,"state":0}`
	if err != nil || string(wire) != expected {
		t.Fatalf("external spool = %s, error = %v", wire, err)
	}
}

func TestPCCFSSettingsReplay(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("box") {
		case nativeCFSFields:
			fmt.Fprint(w, nativeInventoryFixture)
		case "cloud_cfs_settings":
			fmt.Fprint(w, `{"result":{"status":{"box":{"cloud_cfs_settings":{"cSelfTest":1}}}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &rpcDispatcher{backend: backend, cfg: registration.Config{Printer: registration.PrinterConfig{
		Controls: registration.ControlConfig{NativeCFS: true, CFSModel: "MF003", PeripheralProfile: "stock-k2"},
	}}}
	topic, reply, attributes := d.dispatch(context.Background(), requestPrefix+"1", false,
		[]byte(`{"method":"get","params":{"cfsInfo":1}}`))
	const expected = `{"autoRefill":1,"cAutoFeed":0,"cAutoUpdateFilament":0,"cSelfTest":1,"cfsName":"MF003","code":0,"result":{"autoRefill":1,"cAutoFeed":0,"cAutoUpdateFilament":0,"cSelfTest":1,"cfsName":"MF003"}}`
	if topic != responsePrefix+"1" || string(reply) != expected || len(attributes) != 0 {
		t.Fatalf("unexpected CFS settings reply: %s %s, attributes=%s", topic, reply, attributes)
	}
}

func TestPCCFSInventoryReplay(t *testing.T) {
	data, err := os.ReadFile("../../docs/creality-cloud/fixtures/tk-pc-cfs-inventory.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Backend            json.RawMessage
		PeriodicAttributes map[string]any `json:"periodic_attributes"`
		Steps              []struct {
			Topic string
			Body  json.RawMessage
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Steps) != 2 {
		t.Fatalf("expected request and reply, found %d steps", len(fixture.Steps))
	}
	var native struct {
		Result struct {
			Status map[string]any
		}
	}
	if err := json.Unmarshal(fixture.Backend, &native); err != nil {
		t.Fatal(err)
	}
	native.Result.Status["webhooks"] = map[string]any{"state": "ready"}
	native.Result.Status["print_stats"] = map[string]any{"state": "standby", "filename": "", "print_duration": 0}
	native.Result.Status["virtual_sdcard"] = map[string]any{"progress": 0}
	native.Result.Status["extruder"] = map[string]any{"target": 0, "temperature": 24}
	native.Result.Status["heater_bed"] = map[string]any{"target": 0, "temperature": 25}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/printer/print/preparation_options" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path != "/printer/objects/query" {
			t.Error("unexpected inventory endpoint")
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("box") {
		case nativeCFSFields:
			w.Write(fixture.Backend)
		case nativeCFSFields + ",operation,filament_detected,cloud_cfs_settings":
			json.NewEncoder(w).Encode(native)
		default:
			t.Error("unexpected inventory query")
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &rpcDispatcher{backend: backend, cfg: registration.Config{Printer: registration.PrinterConfig{
		Controls: registration.ControlConfig{NativeCFS: true, PeripheralProfile: "stock-k2"},
	}}}
	request, response := fixture.Steps[0], fixture.Steps[1]
	topic, reply, attributes := d.dispatch(context.Background(), request.Topic, false, request.Body)
	var actual, expected any
	if topic != response.Topic || len(attributes) != 0 || json.Unmarshal(reply, &actual) != nil ||
		json.Unmarshal(response.Body, &expected) != nil || !reflect.DeepEqual(actual, expected) {
		t.Fatalf("CFS replay returned %s %s, want %s %s", topic, reply, response.Topic, response.Body)
	}
	periodic, _, err := snapshot(context.Background(), backend, "", d.cfg.Printer.Controls)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"cfsConnect", "cfsInsert", "multicolor"} {
		if periodic[key] != 1 {
			t.Errorf("periodic %s = %v, want 1", key, periodic[key])
		}
	}
	boxes, err := json.Marshal(periodic["boxsInfo"])
	if err != nil || json.Unmarshal(boxes, &actual) != nil || fixture.PeriodicAttributes["boxsInfo"] == nil ||
		!reflect.DeepEqual(actual, fixture.PeriodicAttributes["boxsInfo"]) {
		t.Fatalf("periodic boxsInfo returned %s, want %v", boxes, fixture.PeriodicAttributes["boxsInfo"])
	}
}

// Native box._runout_status and box._slot_status fields from the merged
// Klipper contract; synthetic spool profiles replace owner-specific values.
func TestNativeActiveRefillAndRFIDRPC(t *testing.T) {
	for _, tc := range []struct {
		name, state, chain, expected string
	}{
		{"printing", "printing", `[3,1]`, `[["PLA","#FF3366FF",["T1A","T1D","T1B"],"PLA"]]`},
		{"paused", "paused", `[3,1]`, `[["PLA","#FF3366FF",["T1A","T1D","T1B"],"PLA"]]`},
		{"idle", "standby", `[3,1]`, `[]`},
		{"duplicate", "printing", `[3,3]`, `[]`},
		{"external", "printing", `[4]`, `[]`},
		{"source in chain", "printing", `[0]`, `[]`},
		{"wrong material", "printing", `[3,2]`, `[]`},
		{"empty", "printing", `[]`, `[]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/printer/objects/query" || (r.URL.Query().Get("box") != nativeCFSFields && r.URL.Query().Get("box") != nativeCFSFields+",operation,filament_detected,"+nativeRFIDFields) {
					t.Errorf("unexpected inventory request %s", r.URL)
				}
				fmt.Fprintf(w, `{"result":{"status":{"webhooks":{"state":"ready"},"print_stats":{"state":%q,"filename":"fixture.gcode","print_duration":40},"virtual_sdcard":{"progress":0.2},"extruder":{"temperature":210,"target":210},"heater_bed":{"temperature":60,"target":60},"box":{
				"api_version":1,"api_revision":7,"data_ready":true,"driver_ready":true,
				"loaded_slot":-1,"runout_swap_enabled":true,"runout":{"loaded_slot":0,"chain":%s,"leftover_mm":1400},
				"boxes":[{"address":1,"online":true,"slots":[0,1,2,3]}],
				"slots":[{"index":0,"present":false,"material":"","color":"","rfid_reading":false,"rfid_refresh_active":true},
				{"index":1,"present":true,"material":"PLA","color":"#3366ff","rfid_percent":null,"rfid_reading":true,"rfid_refresh_active":false},
				{"index":2,"present":true,"material":"PETG","color":"#ff0000","rfid_percent":20,"rfid_refresh_active":true},
				{"index":3,"present":true,"material":"PLA","color":"#3366ff","rfid_percent":null,"rfid_reading":false},
				{"index":4,"external":true,"present":true}]}}}}`, tc.state, tc.chain)
			}))
			defer server.Close()
			backend, err := newMoonraker(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			d := &rpcDispatcher{backend: backend, cfg: registration.Config{Printer: registration.PrinterConfig{
				Controls: registration.ControlConfig{NativeCFS: true},
			}}}
			_, reply, _ := d.dispatch(context.Background(), requestPrefix+"1", false, []byte(`{"method":"get","params":{"cfsList":1}}`))
			var data struct {
				Code   *int
				Groups json.RawMessage                       `json:"same_material"`
				Boxes  []struct{ PortList []map[string]any } `json:"cfsList"`
			}
			if json.Unmarshal(reply, &data) != nil || data.Code == nil || *data.Code != 0 || string(data.Groups) != tc.expected || len(data.Boxes) != 1 {
				t.Fatalf("unexpected reply: %s", reply)
			}
			ports := data.Boxes[0].PortList
			if ports[0]["attach"] != false || ports[0]["state"] != float64(0) || ports[1]["state"] != float64(1) || ports[2]["state"] != float64(1) || ports[3]["state"] != float64(0) {
				t.Fatalf("incorrect attachment/RFID status: %v", ports)
			}
			periodic, _, err := snapshot(context.Background(), backend, "", d.cfg.Printer.Controls)
			if err != nil {
				t.Fatal(err)
			}
			groups, err := json.Marshal(periodic["same_material"])
			if err != nil || string(groups) != tc.expected {
				t.Fatalf("periodic groups %s, error %v", groups, err)
			}
		})
	}
}

func TestNativeRunoutCapturedStatusReplay(t *testing.T) {
	// Reduced from a real revision-7 printing snapshot: source inlet 1
	// already empty, candidate 3 present, chain [3], 688 mm of tail.
	// No printer identity, filename, user profile names or private details.
	const payload = `{"api_version":1,"api_revision":7,"data_ready":true,"driver_ready":true,
	"loaded_slot":1,"runout_swap_enabled":true,"runout":{"loaded_slot":1,"chain":[3],"leftover_mm":688},
	"boxes":[{"address":1,"online":true,"slots":[0,1,2,3]}],"slots":[
	{"index":0,"present":true,"material":"PLA","color":"#FCE300","rfid_percent":32,"rfid_reading":false},
	{"index":1,"present":false,"material":"PLA","color":"#C12E1F","rfid_percent":null,"rfid_reading":false},
	{"index":2,"present":true,"material":"PLA","color":"#4C8D2B","rfid_percent":68,"rfid_reading":false},
	{"index":3,"present":true,"material":"PLA","color":"#C12E1F","rfid_percent":100,"rfid_reading":false},
	{"index":4,"external":true,"present":true,"material":"PLA","color":"#9D432C","rfid_percent":null,"rfid_reading":false}]}`
	var native nativeCFS
	if err := json.Unmarshal([]byte(payload), &native); err != nil {
		t.Fatal(err)
	}
	for _, refilled := range []bool{false, true} {
		if refilled {
			// Refilled inlet now has a different profile; the chain still
			// describes the outgoing filament, not the replacement at inlet 1.
			present := true
			native.Slots[1].Present = &present
			native.Slots[1].Material, native.Slots[1].Color = "PETG", "#112233"
		}
		inventory, err := native.inventory("", true)
		if err != nil {
			t.Fatal(err)
		}
		groups, err := json.Marshal(inventory["same_material"])
		if err != nil || string(groups) != `[["PLA","#FFC12E1F",["T1B","T1D"],"PLA"]]` {
			t.Fatalf("refilled=%t: groups %s, error %v", refilled, groups, err)
		}
	}
}
