package main

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func TestFactoryModel(t *testing.T) {
	path := t.TempDir() + "/system.sock"
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		var req struct {
			Version int
			Method  string
		}
		if json.NewDecoder(c).Decode(&req) == nil && req.Method == "factory.model" && req.Version == 1 {
			c.Write([]byte(`{"result":{"model":"K2Plus"}}` + "\n"))
		}
	}()
	if got, err := factoryModel(path); err != nil || got != "K2Plus" {
		t.Fatal(got, err)
	}
}

func TestPrinterAddresses(t *testing.T) {
	addresses := map[string]string{"eth0": "192.168.1.3", "wlan0": "10.1.1.4"}
	lookup := func(name string) ([]net.Addr, error) {
		return []net.Addr{&net.IPNet{IP: net.ParseIP(addresses[name])}}, nil
	}
	if printerIPv4(lookup) != addresses["eth0"] {
		t.Fatal("wired preference")
	}
	addresses["eth0"] = "203.0.113.1"
	if printerIPv4(lookup) != addresses["wlan0"] {
		t.Fatal("Wi-Fi fallback")
	}
	delete(addresses, "wlan0")
	if printerIPv4(lookup) != "" {
		t.Fatal("unexpected address")
	}
}

func TestPrinterLANChanges(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	var addr atomic.Value
	addr.Store("")
	changes := make(chan string, 8)
	stop, err := followPrinterLAN(r, func() string { return addr.Load().(string) }, func(ip string) (func(), error) {
		changes <- ip
		return func() { changes <- "stop" }, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	expect := func(want string) {
		t.Helper()
		select {
		case got := <-changes:
			if got != want {
				t.Fatalf("%s vs %s", got, want)
			}
		case <-time.After(time.Second):
			t.Fatal("missing change", want)
		}
	}
	change := func(ip string) {
		addr.Store(ip)
		if _, err := w.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
	}
	change("192.168.1.3")
	expect("192.168.1.3")
	change("10.1.1.4")
	expect("stop")
	expect("10.1.1.4")
	change("")
	expect("stop")
	change("10.1.1.4")
	expect("10.1.1.4")
	stop()
	expect("stop")
}
func TestStopAddressEvents(t *testing.T) {
	events, err := addressEvents()
	if err != nil {
		t.Fatal(err)
	}
	stop, err := followPrinterLAN(events, func() string { return "" }, nil)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	stop()
}

func TestPrinterProxyHTTP(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	cfg := registration.Config{Printer: registration.PrinterConfig{Model: "K2 Pro"}, LAN: registration.LANConfig{Bind: "192.0.2.1", DiscoveryOnly: true, HTTPPort: l.Addr().(*net.TCPAddr).Port}}
	l.Close()
	stop, err := startLANAt(t.Context(), cfg, nil, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	client := http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + addr + "/info")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var info struct{ Model string }
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil || info.Model != "F012" {
		t.Fatal(err, info)
	}
}

func TestPrinterLANRetriesBusyPortWithoutAnotherEvent(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	address := busy.Addr().String()
	attempts := make(chan error, 4)
	var ready atomic.Bool
	stop, err := followPrinterLAN(r, func() string {
		if ready.Load() {
			return "127.0.0.1"
		}
		return ""
	}, func(string) (func(), error) {
		l, err := net.Listen("tcp4", address)
		attempts <- err
		if err != nil {
			return nil, err
		}
		return func() { l.Close() }, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	ready.Store(true)
	if _, err = w.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-attempts:
		if err == nil {
			t.Fatal("test port was free")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missed address event")
	}
	busy.Close()
	select {
	case err := <-attempts:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("listener never retried after port release")
	}
}
