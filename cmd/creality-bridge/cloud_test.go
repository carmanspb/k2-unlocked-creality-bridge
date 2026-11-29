package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
	"github.com/eclipse/paho.mqtt.golang/packets"
)

func TestCloudSessionCorrelatesAndDeduplicatesMQTTRequests(t *testing.T) {
	var pauses atomic.Int32
	moonrakerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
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
	listener.SetDeadline(time.Now().Add(5 * time.Second))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cfg := registration.Config{Printer: registration.PrinterConfig{Model: "K2 Plus", MAC: "020000000001"}}
	dispatcher := &rpcDispatcher{cfg: cfg, backend: backend, completed: make(map[string]rpcReply)}
	dispatcher.transfers = newCloudTransfers(nil, backend, nil)
	defer dispatcher.transfers.close()
	done := make(chan error, 1)
	go func() {
		done <- cloudSession(ctx, cfg, backend, "tcp://"+listener.Addr().String(),
			"fixture-token", dispatcher, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()

	conn, err := listener.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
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
	subscribe, ok := read().(*packets.SubscribePacket)
	if !ok {
		t.Fatal("expected MQTT subscription")
	}
	suback := packets.NewControlPacket(packets.Suback).(*packets.SubackPacket)
	suback.MessageID = subscribe.MessageID
	suback.ReturnCodes = make([]byte, len(subscribe.Topics))
	for i := range suback.ReturnCodes {
		suback.ReturnCodes[i] = 1
	}
	send(suback)
	for id := uint16(1); id <= 2; id++ {
		request := packets.NewControlPacket(packets.Publish).(*packets.PublishPacket)
		request.Qos, request.MessageID, request.TopicName = 1, id, requestPrefix+"42"
		request.Payload = []byte(`{"method":"set","params":{"pause":1}}`)
		send(request)
	readReply:
		for {
			switch packet := read().(type) {
			case *packets.PublishPacket:
				ack := packets.NewControlPacket(packets.Puback).(*packets.PubackPacket)
				ack.MessageID = packet.MessageID
				send(ack)
				if packet.TopicName == responsePrefix+"42" {
					if string(packet.Payload) != `{"code":0}` {
						t.Fatalf("unexpected RPC reply: %s", packet.Payload)
					}
					break readReply
				}
			case *packets.PubackPacket:
			default:
				t.Fatalf("unexpected MQTT packet: %T", packet)
			}
		}
	}
	if calls := pauses.Load(); calls != 1 {
		t.Fatalf("Moonraker pause calls=%d, want 1", calls)
	}
	conn.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("session returned no error after broker disconnect")
		}
	case <-ctx.Done():
		t.Fatal("session did not exit after broker disconnect")
	}
}
