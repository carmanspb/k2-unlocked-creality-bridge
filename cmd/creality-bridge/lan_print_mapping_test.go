package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const testLANColorMatch = `{"method":"set","params":{"colorMatch":{"path":"/mnt/UDISK/printer_data/gcodes/part.gcode","list":[{"id":"T1B","type":"PLA","color":"#123456","boxId":1,"materialId":3},{"id":"T1C","type":"PETG","color":"#654321","boxId":2,"materialId":0}]}}}`
const testLANMultiColorPrint = `{"method":"set","params":{"multiColorPrint":{"gcode":"/usr/data/printer_data/gcodes/part.gcode","enableSelfTest":0}}}`

const submissionAgent = "Creality-Slicer/v7.3.4.6465 (dark) Mozilla/5.0"

func TestLANMappedPrintSurvivesClientClosingSocket(t *testing.T) {
	t.Run("native", func(t *testing.T) { testLANMappedPrint(t, nil) })
	t.Run("submission window", func(t *testing.T) {
		testLANMappedPrint(t, http.Header{"Origin": {"null"}, "User-Agent": {submissionAgent}})
	})
}

func testLANMappedPrint(t *testing.T, headers http.Header) {
	scripts := make(chan string, 2)
	moonraker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/printer/gcode/script":
			var body struct{ Script string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			scripts <- body.Script
			fmt.Fprint(w, `{"result":"ok"}`)
		case "/printer/objects/query":
			if r.URL.Query().Has("virtual_sdcard") {
				fmt.Fprint(w, `{"result":{"status":{"virtual_sdcard":{"calibrate":false}}}}`)
				return
			}
			fmt.Fprint(w, `{"result":{"status":{"box":{
				"api_version":1,"api_revision":6,"data_ready":true,"driver_ready":true,"runout_swap_enabled":true,
				"boxes":[{"address":1,"online":true,"slots":[0,1,2,3]},{"address":2,"online":true,"slots":[4,5,6,7]}],
				"slots":[{"index":0},{"index":1},{"index":2},{"index":3},{"index":4},{"index":5},{"index":6},{"index":7}],
				"print_mapping_version":1,"print_info":{"filename":"part.gcode","tools":[{"tool":1},{"tool":2}]}
			}}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer moonraker.Close()
	backend, err := newMoonraker(moonraker.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service := &lanService{ctx: ctx, backend: backend}
	server := httptest.NewServer(http.HandlerFunc(service.websocket))
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), headers)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := conn.ReadMessage(); err != nil {
		t.Fatal(err)
	}
	for _, frame := range []string{testLANColorMatch, testLANMultiColorPrint} {
		if frame == testLANColorMatch {
			frame = strings.Replace(frame, `"list":[`, `"list":[{"id":"T1A","type":"PLA","color":"#000000","boxId":1,"materialId":0},`, 1)
		} else {
			frame = strings.Replace(frame, `"enableSelfTest":0`, `"enableSelfTest":1`, 1)
		}
		if err := conn.WriteMessage(websocket.TextMessage, []byte(frame)); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""),
		time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`BOX_PRINT_INFO FILENAME="part.gcode"`, `BOX_PRINT_START FILENAME="part.gcode" MAP=1:3,2:4 CALIBRATE=1`} {
		select {
		case got := <-scripts:
			if got != want {
				t.Fatalf("Moonraker command %q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("Moonraker did not receive %q", want)
		}
	}
}

func TestLANMappingRejectsWrongFileAndDoesNotLeakAcrossSockets(t *testing.T) {
	ctx := context.Background()
	service := &lanService{}
	first, second := &lanPrintMatch{}, &lanPrintMatch{}
	send := func(session *lanPrintMatch, data string) map[string]any {
		t.Helper()
		var req lanRequest
		if err := json.Unmarshal([]byte(data), &req); err != nil {
			t.Fatal(err)
		}
		return service.request(ctx, req, session)
	}
	if reply := send(first, testLANColorMatch); reply != nil {
		t.Fatalf("color match returned %v", reply)
	}
	if reply := send(second, testLANMultiColorPrint); reply["err"] == nil {
		t.Fatal("second client inherited another client's mapping")
	}
	if reply := send(first, strings.Replace(testLANMultiColorPrint, "part.gcode", "other.gcode", 1)); reply["err"] == nil {
		t.Fatal("mapping applied to a different file")
	}
	if reply := send(first, testLANMultiColorPrint); reply["err"] == nil {
		t.Fatal("used mapping remained available on retry")
	}
}

func TestLANCalibratedSpoolStartUsesKlipperCommand(t *testing.T) {
	for _, firmware := range []struct {
		name   string
		status string
	}{
		{"supported", `{"calibrate":false}`},
		{"older", `{}`},
	} {
		t.Run(firmware.name, func(t *testing.T) {
			scripts := make(chan string, 1)
			moonraker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/printer/objects/query":
					if r.URL.Query().Get("virtual_sdcard") != "calibrate" {
						t.Error("Missing Klipper calibration capability query")
					}
					fmt.Fprintf(w, `{"result":{"status":{"virtual_sdcard":%s}}}`, firmware.status)
				case "/printer/gcode/script":
					var body struct{ Script string }
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
						http.Error(w, "Invalid script request", http.StatusBadRequest)
						return
					}
					scripts <- body.Script
					fmt.Fprint(w, `{"result":"ok"}`)
				default:
					t.Errorf("Unexpected Moonraker route %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer moonraker.Close()
			backend, err := newMoonraker(moonraker.URL)
			if err != nil {
				t.Fatal(err)
			}
			service := &lanService{backend: backend}
			var request lanRequest
			frame := []byte(`{"method":"set","params":{"opGcodeFile":"printprt:/mnt/UDISK/printer_data/gcodes/Part \"A\"; test.gcode","enableSelfTest":1}}`)
			if err := json.Unmarshal(frame, &request); err != nil {
				t.Fatal(err)
			}
			reply := service.request(context.Background(), request, &lanPrintMatch{})
			if firmware.name == "older" {
				if reply["err"] == nil || len(scripts) != 0 {
					t.Fatalf("Unsupported firmware must reject the calibrated start: %v", reply)
				}
				return
			}
			if reply != nil || len(scripts) != 1 {
				t.Fatalf("Expected a Klipper start command, got %v", reply)
			}
			want := `SDCARD_PRINT_FILE FILENAME="Part \"A\"; test.gcode" CALIBRATE=1`
			if got := <-scripts; got != want {
				t.Errorf("Moonraker command %q, want %q", got, want)
			}
		})
	}
}

func TestLANRejectsBrowserHandshakes(t *testing.T) {
	service := &lanService{ctx: context.Background()}
	server := httptest.NewServer(http.HandlerFunc(service.websocket))
	defer server.Close()
	for name, headers := range map[string]http.Header{
		"browser":         {"Origin": {"https://example.org"}, "User-Agent": {submissionAgent}},
		"opaque":          {"Origin": {"null"}, "User-Agent": {"Mozilla/5.0"}},
		"missing agent":   {"Origin": {"null"}},
		"empty origin":    {"Origin": {""}},
		"duplicate":       {"Origin": {"null", "https://example.org"}, "User-Agent": {submissionAgent}},
		"suffix":          {"Origin": {"null"}, "User-Agent": {"Mozilla/5.0 " + submissionAgent}},
		"invalid version": {"Origin": {"null"}, "User-Agent": {"Creality-Slicer/v7.3.4fake"}},
	} {
		t.Run(name, func(t *testing.T) {
			conn, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), headers)
			if conn != nil {
				conn.Close()
			}
			if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
				t.Fatalf("expected forbidden, got %v, %v", resp, err)
			}
		})
	}
}
