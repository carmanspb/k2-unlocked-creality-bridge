package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func TestManagedFeatures(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	cfg := registration.Config{MoonrakerURL: "http://127.0.0.1:1", StateDir: filepath.Join(t.TempDir(), "state"),
		LAN:   registration.LANConfig{Bind: "127.0.0.1", DiscoveryOnly: true, HTTPPort: l.Addr().(*net.TCPAddr).Port},
		Cloud: registration.CloudConfig{MQTTTransport: "tls"}}
	l.Close()
	b := managedBridge{cfg: cfg, logger: slog.Default()}
	ctx := t.Context()
	defer b.stop(false)
	defer b.stop(true)
	if err := b.restore(ctx); err != nil {
		t.Fatal(err)
	}
	if st := b.handle(ctx, "cloud.on"); !st.Print || st.Cloud || st.Error != "cloud_start_failed" {
		t.Fatal(st)
	}
	if st := b.handle(ctx, "print.off"); st.Print || b.backend != nil {
		t.Fatal("idle backend retained", st)
	}
	l, err = net.Listen("tcp4", addr)
	if err != nil {
		t.Fatal("Print port retained", err)
	}
	if err := b.restore(ctx); err != nil || b.backend != nil {
		t.Fatal("idle restart", err)
	}
	if st := b.handle(ctx, "print.on"); st.Print || st.Error != "print_start_failed" || b.backend != nil {
		t.Fatal(st)
	}
	l.Close()
	if st := b.handle(ctx, "print.on"); !st.Print || st.Cloud {
		t.Fatal(st)
	}
	shared := b.backend
	// Simulate an active session without contacting the public broker.
	child, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	b.cancelCloud, b.cloudDone, b.modes.Cloud = cancel, done, true
	go func() { <-child.Done(); done <- nil }()
	if st := b.handle(ctx, "print.off"); st.Print || !st.Cloud || b.backend != shared {
		t.Fatal(st)
	}
	if st := b.handle(ctx, "print.on"); !st.Print || !st.Cloud || b.backend != shared {
		t.Fatal(st)
	}
	if st := b.handle(ctx, "delete"); !st.Print || st.Cloud || st.Error != "" || child.Err() == nil {
		t.Fatal(st)
	}
	if modes, err := registration.LoadModes(cfg); err != nil || modes != (registration.Modes{Print: true}) {
		t.Fatal(modes, err)
	}
}

func TestManagedSocket(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "control.sock")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b := managedBridge{cfg: registration.Config{StateDir: filepath.Join(dir, "state")}, logger: slog.Default()}
	done := make(chan error, 1)
	go func() { done <- b.serve(ctx, path) }()
	for _, cmd := range []string{"status", "config.get", "cloud.on\nprint.on"} {
		var conn net.Conn
		var err error
		for i := 0; i < 100; i++ {
			conn, err = net.Dial("unix", path)
			if err == nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
			t.Fatal(info, err)
		}
		conn.SetDeadline(time.Now().Add(time.Second))
		conn.Write([]byte(cmd + "\n"))
		var st bridgeReply
		err = json.NewDecoder(conn).Decode(&st)
		conn.Close()
		if err != nil || st.Print || st.Cloud || (cmd == "status") != (st.Error == "") {
			t.Fatal(st, err)
		}
	}
	cancel()
	if err := <-done; err != nil || b.backend != nil {
		t.Fatal("shutdown", err)
	}
}

func TestTouchscreenDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "control.sock")
	for _, mode := range []os.FileMode{0710, os.ModeSetgid | 0770, 0755} {
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		if l, err := privateListener(path); err == nil {
			l.Close()
			t.Fatal("accepted unsafe mode", mode)
		}
	}
	if err := os.Chmod(dir, os.ModeSetgid|0710); err != nil {
		t.Fatal(err)
	}
	l, err := privateListener(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0660 {
		t.Fatal(info, err)
	}
}
