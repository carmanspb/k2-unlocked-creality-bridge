package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
	"github.com/eclipse/paho.mqtt.golang/packets"
	"github.com/gorilla/websocket"
)

func TestLANCatalogDoesNotBlockStopOnSameSocket(t *testing.T) {
	entered, release, cancelled := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	backendServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/server/files/list":
			once.Do(func() { close(entered) })
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			io.WriteString(w, `{"result":[]}`)
		case "/printer/print/cancel":
			close(cancelled)
			io.WriteString(w, `{"result":"ok"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer backendServer.Close()
	backend, _ := newMoonraker(backendServer.URL)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	service := &lanService{ctx: ctx, backend: backend}
	server := httptest.NewServer(http.HandlerFunc(service.websocket))
	defer server.Close()
	socket, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	if _, _, err = socket.ReadMessage(); err != nil {
		t.Fatal(err)
	}
	if err = socket.WriteJSON(lanRequest{Method: "get", Params: map[string]json.RawMessage{"reqGcodeList": json.RawMessage("1")}}); err != nil {
		t.Fatal(err)
	}
	<-entered
	defer close(release)
	if err = socket.WriteJSON(lanRequest{Method: "set", Params: map[string]json.RawMessage{"stop": json.RawMessage("1")}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-cancelled:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Stop waited for file listing on the same LAN socket")
	}
}

func TestCloudCatalogKeepsFirstReplyAndDoesNotBlockStop(t *testing.T) {
	entered, release, cancelled := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var metadataCalls atomic.Int32
	backendServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/server/files/list":
			io.WriteString(w, `{"result":[{"path":"part.gcode","size":12,"modified":1,"permissions":"r"}]}`)
		case "/server/files/metadata":
			metadataCalls.Add(1)
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			io.WriteString(w, `{"result":{"filename":"part.gcode","thumbnails":[{"relative_path":".thumbs/part.png","width":128,"height":128,"size":100}]}}`)
		case "/printer/print/cancel":
			close(cancelled)
			io.WriteString(w, `{"result":"ok"}`)
		default:
			http.Error(w, "offline", 503)
		}
	}))
	defer backendServer.Close()
	backend, _ := newMoonraker(backendServer.URL)
	cfg := registration.Config{Printer: registration.PrinterConfig{Model: "K2 Plus", MAC: "020000000001", MediaBaseURL: "http://media.invalid"}}
	dispatcher := &rpcDispatcher{cfg: cfg, backend: backend, transfers: newCloudTransfers(nil, backend, nil)}
	defer dispatcher.transfers.close()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	sessionDone := make(chan error, 1)
	go func() {
		var ready time.Time
		sessionDone <- cloudSession(ctx, cfg, backend, "tcp://"+listener.Addr().String(), "synthetic-token", dispatcher, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Second, &ready)
	}()
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(8 * time.Second))
	var writeMu sync.Mutex
	send := func(packet packets.ControlPacket) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return packet.Write(conn)
	}
	ready, brokerDone := make(chan struct{}), make(chan struct{})
	responses := make(chan *packets.PublishPacket, 16)
	go func() {
		defer close(brokerDone)
		var readyOnce sync.Once
		for {
			packet, err := packets.ReadPacket(conn)
			if err != nil {
				return
			}
			switch p := packet.(type) {
			case *packets.ConnectPacket:
				send(packets.NewControlPacket(packets.Connack))
			case *packets.SubscribePacket:
				ack := packets.NewControlPacket(packets.Suback).(*packets.SubackPacket)
				ack.MessageID = p.MessageID
				ack.ReturnCodes = []byte{1}
				send(ack)
			case *packets.PublishPacket:
				ack := packets.NewControlPacket(packets.Puback).(*packets.PubackPacket)
				ack.MessageID = p.MessageID
				send(ack)
				readyOnce.Do(func() { close(ready) })
				if strings.HasPrefix(p.TopicName, responsePrefix) {
					responses <- p
				}
			}
		}
	}()
	defer func() { cancel(); conn.Close(); <-sessionDone; <-brokerDone }()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal("MQTT session did not start")
	}
	request := func(packetID uint16, id, body string) {
		p := packets.NewControlPacket(packets.Publish).(*packets.PublishPacket)
		p.Qos = 1
		p.MessageID = packetID
		p.TopicName = requestPrefix + id
		p.Payload = []byte(body)
		if err := send(p); err != nil {
			t.Fatal(err)
		}
	}
	body := `{"method":"get","params":{"pFileList":1}}`
	request(100, "1", body)
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("catalog did not request metadata")
	}
	request(101, "1", body)
	request(102, "2", `{"method":"set","params":{"stop":1}}`)
	select {
	case <-cancelled:
	case <-time.After(500 * time.Millisecond):
		close(release)
		t.Fatal("Stop waited for metadata on the same MQTT session")
	}
	close(release)
	var catalogs, stops int
	for catalogs < 2 || stops < 1 {
		select {
		case p := <-responses:
			switch p.TopicName {
			case responsePrefix + "1":
				if !strings.Contains(string(p.Payload), `http://media.invalid/gcodes/.thumbs/part.png`) {
					t.Fatalf("first catalog lost its thumbnail: %s", p.Payload)
				}
				catalogs++
			case responsePrefix + "2":
				if string(p.Payload) != `{"code":0}` {
					t.Fatalf("Stop: %s", p.Payload)
				}
				stops++
			}
		case <-ctx.Done():
			t.Fatal("catalog or Stop reply missing")
		}
	}
	if metadataCalls.Load() != 1 {
		t.Fatalf("duplicate RPC performed %d metadata queries", metadataCalls.Load())
	}
}

func TestCatalogInvalidationDoesNotBlockControls(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	backendServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/server/files/list":
			io.WriteString(w, `{"result":[{"path":"part.gcode","size":12,"modified":1,"permissions":"rw"}]}`)
		case "/server/files/metadata":
			once.Do(func() { close(entered) })
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			io.WriteString(w, `{"result":{"filename":"part.gcode"}}`)
		default:
			io.WriteString(w, `{"result":"ok"}`)
		}
	}))
	defer backendServer.Close()
	backend, _ := newMoonraker(backendServer.URL)
	d := &rpcDispatcher{cfg: registration.Config{Printer: registration.PrinterConfig{MediaBaseURL: "http://media.invalid"}}, backend: backend}
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.dispatch(t.Context(), requestPrefix+"1", false, []byte(`{"method":"get","params":{"reqGcodeFile":0}}`))
	}()
	<-entered
	d.catalogVersion.Add(1)
	d.mu.Lock()
	d.cfg.ChamberHeater = "heater_generic changed"
	d.mu.Unlock()
	_, reply, _ := d.dispatch(t.Context(), requestPrefix+"2", false, []byte(`{"method":"set","params":{"stop":1}}`))
	close(release)
	<-done
	if string(reply) != `{"code":0}` {
		t.Fatal(fmt.Sprintf("Stop: %s", reply))
	}
	d.catalogMu.Lock()
	defer d.catalogMu.Unlock()
	if d.tkCatalog != nil {
		t.Fatal("invalidated catalog was repopulated by stale read")
	}
}
