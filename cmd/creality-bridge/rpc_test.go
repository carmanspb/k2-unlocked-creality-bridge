package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestPrintControlRPC(t *testing.T) {
	calls := make(chan string, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("unexpected Moonraker method %s", r.Method)
		}
		calls <- r.URL.Path
		fmt.Fprint(w, `{"result":"ok"}`)
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &rpcDispatcher{backend: backend, completed: make(map[string]rpcReply)}
	pause := `{"method":"set","params":{"pause":1}}`
	for _, step := range []struct {
		id, body, result string
		retained         bool
	}{
		{"1", pause, `{"code":0}`, false},
		{"1", pause, `{"code":0}`, false},
		{"1", `{"method":"set","params":{"pause":0}}`, `{"code":-1}`, false},
		{"2", `{"params":{"pause":0},"method":"set"}`, `{"code":0}`, false},
		{"3", `{"method":"set","params":{"stop":2}}`, `{"code":0}`, false},
		{"4", `{"method":"set","params":{"stop":1}}`, `{"code":0}`, false},
		{"5", `{"method":"set","params":{"stop":0,"stop":1}}`, `{"code":-1}`, false},
		{"6", `{"method":"set","params":{"stop":true}}`, `{"code":-1}`, false},
		{"7", pause, "", true},
	} {
		topic, response, _ := d.dispatch(context.Background(), requestPrefix+step.id, step.retained, []byte(step.body))
		if string(response) != step.result || (step.result != "" && topic != responsePrefix+step.id) {
			t.Fatalf("request %s: got %s %s; want %s", step.id, topic, response, step.result)
		}
	}
	close(calls)
	var paths []string
	for value := range calls {
		paths = append(paths, value)
	}
	if !reflect.DeepEqual(paths, []string{"/printer/print/pause", "/printer/print/resume", "/printer/print/cancel"}) {
		t.Fatalf("unexpected Moonraker calls: %v", paths)
	}
}

func TestRPCHistoryEvictsLargeReadsBeforeCommands(t *testing.T) {
	var d rpcDispatcher
	d.remember("1", rpcReply{body: controlReply(true)})
	for _, id := range []string{"2", "3", "4", "5"} {
		d.remember(id, rpcReply{body: make([]byte, maxRPCBody), readOnly: true})
	}
	if _, ok := d.completed["1"]; !ok {
		t.Fatal("read replies displaced the completed command")
	}
	if _, ok := d.completed["2"]; ok || d.cachedBytes > rpcHistoryBytes {
		t.Fatal("oldest read was not evicted under byte pressure")
	}
}
