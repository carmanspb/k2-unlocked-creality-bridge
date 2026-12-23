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

type catalogFixture struct {
	backend                     *moonraker
	entered, release, cancelled chan struct{}
	blockList                   bool
	enteredOnce, cancelledOnce  sync.Once
	metadataCalls               atomic.Int32
}

func newCatalogFixture(t *testing.T, blockList bool) *catalogFixture {
	t.Helper()
	f := &catalogFixture{entered: make(chan struct{}), release: make(chan struct{}), cancelled: make(chan struct{}), blockList: blockList}
	server := httptest.NewServer(http.HandlerFunc(f.serveHTTP))
	t.Cleanup(server.Close)
	f.backend, _ = newMoonraker(server.URL)
	return f
}

func (f *catalogFixture) serveHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/server/files/list":
		if f.blockList {
			f.wait(r)
		}
		io.WriteString(w, `{"result":[{"path":"part.gcode","size":12,"modified":1,"permissions":"r"}]}`)
	case "/server/files/metadata":
		f.metadataCalls.Add(1)
		f.wait(r)
		io.WriteString(w, `{"result":{"filename":"part.gcode","thumbnails":[{"relative_path":".thumbs/part.png","width":128,"height":128,"size":100}]}}`)
	case "/printer/print/cancel":
		f.cancelledOnce.Do(func() { close(f.cancelled) })
		io.WriteString(w, `{"result":"ok"}`)
	default:
		http.Error(w, "offline", 503)
	}
}

func (f *catalogFixture) wait(r *http.Request) {
	f.enteredOnce.Do(func() { close(f.entered) })
	select {
	case <-f.release:
	case <-r.Context().Done():
	}
}

func TestLANCatalogDoesNotBlockStopOnSameSocket(t *testing.T) {
	f := newCatalogFixture(t, true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	service := &lanService{ctx: ctx, backend: f.backend}
	socket := catalogLANSocket(t, service)
	socket.WriteJSON(lanRequest{Method: "get", Params: map[string]json.RawMessage{"reqGcodeList": json.RawMessage("1")}})
	<-f.entered
	defer close(f.release)
	socket.WriteJSON(lanRequest{Method: "set", Params: map[string]json.RawMessage{"stop": json.RawMessage("1")}})
	select {
	case <-f.cancelled:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Stop waited for file listing on the same LAN socket")
	}
}

func catalogLANSocket(t *testing.T, service *lanService) *websocket.Conn {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(service.websocket))
	t.Cleanup(server.Close)
	socket, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { socket.Close() })
	if _, _, err = socket.ReadMessage(); err != nil {
		t.Fatal(err)
	}
	return socket
}

type catalogBroker struct {
	conn        net.Conn
	mu          sync.Mutex
	ready, done chan struct{}
	responses   chan *packets.PublishPacket
}

func startCatalogSession(t *testing.T, backend *moonraker) *catalogBroker {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	cfg := registration.Config{Printer: registration.PrinterConfig{Model: "K2 Plus", MAC: "020000000001", MediaBaseURL: "http://media.invalid"}}
	dispatcher := &rpcDispatcher{cfg: cfg, backend: backend, transfers: newCloudTransfers(nil, backend, nil)}
	sessionDone := make(chan error, 1)
	go func() {
		var ready time.Time
		sessionDone <- cloudSession(ctx, cfg, backend, "tcp://"+listener.Addr().String(), "synthetic-token", dispatcher, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Second, &ready)
	}()
	conn, err := listener.Accept()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	conn.SetDeadline(time.Now().Add(8 * time.Second))
	broker := &catalogBroker{conn: conn, ready: make(chan struct{}), done: make(chan struct{}), responses: make(chan *packets.PublishPacket, 16)}
	go broker.run()
	t.Cleanup(func() { cancel(); conn.Close(); <-sessionDone; <-broker.done; dispatcher.transfers.close() })
	select {
	case <-broker.ready:
	case <-ctx.Done():
		t.Fatal("MQTT session did not start")
	}
	return broker
}

func (b *catalogBroker) send(packet packets.ControlPacket) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return packet.Write(b.conn)
}

func (b *catalogBroker) run() {
	defer close(b.done)
	var readyOnce sync.Once
	for {
		packet, err := packets.ReadPacket(b.conn)
		if err != nil {
			return
		}
		switch p := packet.(type) {
		case *packets.ConnectPacket:
			b.send(packets.NewControlPacket(packets.Connack))
		case *packets.SubscribePacket:
			ack := packets.NewControlPacket(packets.Suback).(*packets.SubackPacket)
			ack.MessageID = p.MessageID
			ack.ReturnCodes = []byte{1}
			b.send(ack)
		case *packets.PublishPacket:
			ack := packets.NewControlPacket(packets.Puback).(*packets.PubackPacket)
			ack.MessageID = p.MessageID
			b.send(ack)
			readyOnce.Do(func() { close(b.ready) })
			if strings.HasPrefix(p.TopicName, responsePrefix) {
				b.responses <- p
			}
		}
	}
}

func (b *catalogBroker) request(t *testing.T, packetID uint16, id, body string) {
	t.Helper()
	p := packets.NewControlPacket(packets.Publish).(*packets.PublishPacket)
	p.Qos = 1
	p.MessageID = packetID
	p.TopicName = requestPrefix + id
	p.Payload = []byte(body)
	if err := b.send(p); err != nil {
		t.Fatal(err)
	}
}

func TestCloudCatalogKeepsFirstReplyAndDoesNotBlockStop(t *testing.T) {
	f := newCatalogFixture(t, false)
	broker := startCatalogSession(t, f.backend)
	body := `{"method":"get","params":{"pFileList":1}}`
	broker.request(t, 100, "1", body)
	<-f.entered
	broker.request(t, 101, "1", body)
	broker.request(t, 102, "2", `{"method":"set","params":{"stop":1}}`)
	select {
	case <-f.cancelled:
	case <-time.After(500 * time.Millisecond):
		close(f.release)
		t.Fatal("Stop waited for metadata on the same MQTT session")
	}
	close(f.release)
	var catalogs, stops int
	for catalogs < 2 || stops < 1 {
		select {
		case p := <-broker.responses:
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
		case <-time.After(5 * time.Second):
			t.Fatal("catalog or Stop reply missing")
		}
	}
	if f.metadataCalls.Load() != 1 {
		t.Fatalf("duplicate RPC performed %d metadata queries", f.metadataCalls.Load())
	}
}

func TestCatalogInvalidationDoesNotBlockControls(t *testing.T) {
	f := newCatalogFixture(t, false)
	d := &rpcDispatcher{cfg: registration.Config{Printer: registration.PrinterConfig{MediaBaseURL: "http://media.invalid"}}, backend: f.backend}
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.dispatch(t.Context(), requestPrefix+"1", false, []byte(`{"method":"get","params":{"reqGcodeFile":0}}`))
	}()
	<-f.entered
	d.catalogVersion.Add(1)
	d.mu.Lock()
	d.cfg.ChamberHeater = "heater_generic changed"
	d.mu.Unlock()
	_, reply, _ := d.dispatch(t.Context(), requestPrefix+"2", false, []byte(`{"method":"set","params":{"stop":1}}`))
	close(f.release)
	<-done
	if string(reply) != `{"code":0}` {
		t.Fatalf("Stop: %s", reply)
	}
	if cached := d.catalogCache.Load(); cached != nil && cached.generation == d.catalogVersion.Load() {
		t.Fatal("invalidated catalog was repopulated by stale read")
	}
}

func TestDeletionRefreshesFollowingCatalogPages(t *testing.T) {
	var deleted atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/server/files/list":
			var files []gcodeFile
			for i := 0; i < 7; i++ {
				if i == 0 && deleted.Load() {
					continue
				}
				files = append(files, gcodeFile{Path: fmt.Sprintf("part%d.gcode", i), Permissions: "rw"})
			}
			json.NewEncoder(w).Encode(map[string]any{"result": files})
		case "/printer/objects/query":
			io.WriteString(w, `{"result":{"status":{"print_stats":{"state":"standby","filename":""}}}}`)
		case "/server/files/gcodes/part0.gcode":
			deleted.Store(true)
			io.WriteString(w, `{"result":{"action":"delete_file","item":{"root":"gcodes","path":"part0.gcode"}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	backend, _ := newMoonraker(server.URL)
	d := &rpcDispatcher{backend: backend}
	_, reply, _ := d.dispatch(t.Context(), requestPrefix+"1", false, []byte(`{"method":"set","params":{"opGcodeFile":"deletebox:/local/part0.gcode"}}`))
	if strings.Contains(string(reply), `"code":-1`) {
		t.Fatalf("deletion: %s", reply)
	}
	_, reply, _ = d.dispatch(t.Context(), requestPrefix+"2", false, []byte(`{"method":"get","params":{"reqGcodeFile":1}}`))
	if !strings.Contains(string(reply), "part6.gcode") {
		t.Fatalf("page after refreshed deletion: %s", reply)
	}
}

func TestQueuedCatalogReadCannotAdoptMutationGeneration(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"result":[{"path":"old.gcode","permissions":"r"}]}`)
	}))
	defer server.Close()
	backend, _ := newMoonraker(server.URL)
	d := &rpcDispatcher{backend: backend}
	done := make(chan struct{})
	d.catalogMu.Lock()
	go func() {
		defer close(done)
		d.dispatch(t.Context(), requestPrefix+"1", false, []byte(`{"method":"get","params":{"reqGcodeFile":0}}`))
	}()
	deadline := time.Now().Add(time.Second)
	for {
		d.mu.Lock()
		reserved := d.pending["1"] != nil
		if reserved {
			generation := d.catalogVersion.Add(1)
			d.storeCatalog(generation, []gcodeFile{{Path: "fresh.gcode", Permissions: "r"}})
			d.mu.Unlock()
			break
		}
		d.mu.Unlock()
		if time.Now().After(deadline) {
			d.catalogMu.Unlock()
			t.Fatal("catalog request did not reserve its ID")
		}
		time.Sleep(time.Millisecond)
	}
	d.catalogMu.Unlock()
	<-done
	cached := d.catalogCache.Load()
	if cached == nil || cached.generation != 1 || len(cached.files) != 1 || cached.files[0].Path != "fresh.gcode" {
		t.Fatalf("queued read replaced the mutation's refreshed catalog: %+v", cached)
	}
}
