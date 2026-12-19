package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func TestNativeCloudMotion(t *testing.T) {
	for _, step := range []struct {
		command string
		forward bool
		status  int
	}{
		{"G28 X Y", true, http.StatusOK},
		{"G28 Z", true, http.StatusOK},
		{"G0 X12.5Y35 F600", true, http.StatusOK},
		{"G1 E10 F300", true, http.StatusOK},
		{"G1 E-10 F300", true, http.StatusBadRequest},
		{"G28 Z\nG0 E10", false, 0},
		{"M104 S200", false, 0},
	} {
		t.Run(step.command, func(t *testing.T) {
			moves := make(chan string, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/printer/gcode/script" || r.Method != http.MethodPost {
					t.Errorf("unexpected Moonraker request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				var body struct{ Script string }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode script: %v", err)
				}
				moves <- body.Script
				w.WriteHeader(step.status)
				fmt.Fprint(w, `{"result":"ok"}`)
			}))
			defer server.Close()
			backend, err := newMoonraker(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			d := &rpcDispatcher{backend: backend, backendCompatible: true, completed: make(map[string]rpcReply), cfg: registration.Config{
				Printer: registration.PrinterConfig{BackendProfile: "k2-unlocked"},
			}}
			request := fmt.Appendf(nil, `{"method":"set","params":{"gcodeCmd":%q}}`, step.command)
			_, reply, _ := d.dispatch(t.Context(), requestPrefix+"1", false, request)
			if string(reply) != string(controlReply(step.status == http.StatusOK)) {
				t.Errorf("unexpected RPC reply %s", reply)
			}
			select {
			case move := <-moves:
				if !step.forward || move != step.command {
					t.Errorf("unexpected Moonraker command %q", move)
				}
			default:
				if step.forward {
					t.Error("Moonraker did not receive the motion command")
				}
			}
		})
	}
}
