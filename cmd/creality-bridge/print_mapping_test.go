package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func TestCloudLocalMappedPrint(t *testing.T) {
	var scripts []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/server/files/list":
			fmt.Fprint(w, `{"result":[{"path":"part.gcode","permissions":"rw"}]}`)
		case "/server/files/metadata":
			json.NewEncoder(w).Encode(map[string]any{"result": map[string]string{"filename": r.URL.Query().Get("filename")}})
		case "/printer/gcode/script":
			var body struct{ Script string }
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("invalid Moonraker script request")
			}
			scripts = append(scripts, body.Script)
			fmt.Fprint(w, `{"result":"ok"}`)
		case "/printer/objects/query":
			if r.URL.Query().Get("virtual_sdcard") == "calibrate" {
				fmt.Fprint(w, `{"result":{"status":{"virtual_sdcard":{"calibrate":false}}}}`)
				return
			}
			fmt.Fprint(w, `{"result":{"status":{"box":{
				"api_version":1,"api_revision":6,"data_ready":true,"driver_ready":true,"runout_swap_enabled":true,
				"boxes":[{"address":1,"online":true,"slots":[0,1,2,3]}],
				"slots":[{"index":0},{"index":1},{"index":2},{"index":3},{"index":16,"external":true}],
				"print_mapping_version":1,"print_info":{"filename":"part.gcode","tools":[
				  {"tool":0,"color":"#123456","material":"PLA","used_mm":1200},{"tool":1,"color":"#FFFFFF","material":"PETG","used_mm":600}
				]}
			}}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &rpcDispatcher{backend: backend, completed: make(map[string]rpcReply), cfg: registration.Config{
		Printer: registration.PrinterConfig{Controls: registration.ControlConfig{NativeCFS: true}},
	}}
	for i, body := range []string{
		`{"method":"set","params":{"parseLocalGCodeFile":"printbox:/local/unlisted.gcode"}}`,
		`{"method":"get","params":{"queryParseGCode":"/local/unlisted.gcode"}}`,
	} {
		_, reply, _ := d.dispatch(context.Background(), fmt.Sprintf("%s%d", requestPrefix, 101+i), false, []byte(body))
		if string(reply) != `{"code":-1}` || len(scripts) != 0 {
			t.Fatalf("unlisted file triggered preparation: %s, %v", reply, scripts)
		}
	}

	_, detail, _ := d.dispatch(context.Background(), requestPrefix+"100", false,
		[]byte(`{"method":"get","params":{"queryParseGCode":"/local/part.gcode"}}`))
	var details struct {
		Code   *int
		Result json.RawMessage
	}
	const expected = `{"filamentColorUsedList":[1200,600],"filamentsList":[{"cId":"T1A","filamentId":"1","filamentType":"PLA","filamentsColor":"#FF123456"},{"cId":"T1B","filamentId":"2","filamentType":"PETG","filamentsColor":"#FFFFFFFF"}],"progress":100,"state":2,"url":"/local/part.gcode"}`
	if json.Unmarshal(detail, &details) != nil || details.Code == nil || *details.Code != 0 || string(details.Result) != expected {
		t.Fatalf("unexpected file detail: %s", detail)
	}
	for i, tc := range []struct {
		mapping, response string
	}{
		{`[{"filamentId":"T1A","cId":"T1C"}]`, `{"code":-1}`},
		{`[{"filamentId":"T1B","cId":"R1A"},{"filamentType":"PLA","filamentsColor":"#ff123456","cId":"T1C"}]`, `{"code":-1}`},
		{`[{"filamentId":"T1A","cId":"T1C"},{"filamentId":"T1A","cId":"R1A"}]`, `{"code":-1}`},
		{`[{"filamentId":"T1B","filamentType":"PETG","filamentsColor":"#FFFFFFFF","cId":"R1A"},{"filamentId":"","filamentType":"PLA","filamentsColor":"#ff123456","cId":"T1C"}]`, `{"code":0}`},
	} {
		body := fmt.Sprintf(`{"method":"set","params":{"opGcodeFile":"printbox:/local/part.gcode","enableCfs":1,"filamentsList":%s}}`, tc.mapping)
		_, reply, _ := d.dispatch(context.Background(), fmt.Sprintf("%s%d", requestPrefix, i+1), false, []byte(body))
		if string(reply) != tc.response {
			t.Fatalf("mapped print reply=%s want=%s", reply, tc.response)
		}
	}
	want := []string{`BOX_PRINT_INFO FILENAME="part.gcode"`, `BOX_PRINT_INFO FILENAME="part.gcode"`, `BOX_PRINT_INFO FILENAME="part.gcode"`, `BOX_PRINT_START FILENAME="part.gcode" MAP=0:2,1:16`}
	if !slices.Equal(scripts, want) {
		t.Fatalf("Moonraker commands=%q want=%q", scripts, want)
	}

	d.cfg.Printer.Controls.PeripheralProfile = "native-k2"
	for _, tc := range []struct {
		id, options string
		want        []string
	}{
		{"201", `"enableCfs":0`, []string{`SDCARD_PRINT_FILE FILENAME="part.gcode" CALIBRATE=1`}},
		{"202", `"enableCfs":1,"filamentsList":[{"filamentId":"1","cId":"T1C"},{"filamentId":"2","cId":"R1A"}]`, []string{`BOX_PRINT_INFO FILENAME="part.gcode"`, `BOX_PRINT_START FILENAME="part.gcode" MAP=0:2,1:16 CALIBRATE=1`}},
	} {
		scripts = nil
		body := []byte(`{"method":"set","params":{"opGcodeFile":"printbox:/mnt/UDISK/printer_data/gcodes/part.gcode","enableSelfTest":1,"printId":"fixture",` + tc.options + `}}`)
		for range 2 {
			_, reply, attrs := d.dispatch(t.Context(), requestPrefix+tc.id, false, body)
			if string(reply) != `{"code":0}` || len(attrs) != 1 || string(attrs[0]) != `{"opGcodeFile":"printbox:/local/part.gcode","printId":"fixture"}` || !slices.Equal(scripts, tc.want) {
				t.Fatalf("calibrated local start: reply=%s attrs=%s scripts=%q", reply, attrs, scripts)
			}
		}
	}
}
