package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func TestSpaceInfo(t *testing.T) {
	const mib = 1 << 20
	cfg := registration.Config{TemporaryDir: t.TempDir(), LAN: registration.LANConfig{UploadDir: t.TempDir()}}
	storage, err := openTransferStorage(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer storage.close()
	backend := &moonraker{storage: storage, temporaryDirectory: cfg.TemporaryDir}
	d := &rpcDispatcher{backend: backend, completed: make(map[string]rpcReply)}
	l := &lanService{backend: backend, cfg: cfg}
	ctx := context.Background()
	cloudFree, lanFree := uint64(300*mib), uint64(900*mib)
	storage.available = func(root *os.Root) (uint64, error) {
		if root == storage.roots[cfg.TemporaryDir] {
			return cloudFree, nil
		}
		if root == storage.roots[cfg.LAN.UploadDir] {
			return lanFree, nil
		}
		return 0, errors.New("unexpected storage root")
	}
	id := 0
	cloud := func(value string) string {
		id++
		_, body, _ := d.dispatch(ctx, requestPrefix+fmt.Sprint(id), false, []byte(`{"method":"get","params":{"spaceInfo":`+value+`}}`))
		return string(body)
	}
	lan := func() string {
		reply := l.request(ctx, lanRequest{Method: "get", Params: map[string]json.RawMessage{"spaceInfo": json.RawMessage("1")}}, nil)
		data, err := json.Marshal(reply)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	check := func(c, l int) {
		t.Helper()
		if got := cloud("1"); got != fmt.Sprintf(`{"canUseSize":%d,"code":0,"result":{"canUseSize":%d}}`, c, c) {
			t.Fatalf("cloud: %s", got)
		}
		if got := lan(); got != fmt.Sprintf(`{"spaceInfo":{"canUseSize":%d}}`, l) {
			t.Fatalf("LAN: %s", got)
		}
	}
	check(128, 512)
	d.cfg.Printer.Controls.NativeCFS = true
	cloudFree = stagingFreeBytes + 10*mib - 1
	lanFree = stagingFreeBytes + 21*mib
	check(9, 21)
	release, err := storage.reserve(cfg.LAN.UploadDir, 10*mib)
	if err != nil {
		t.Fatal(err)
	}
	check(0, 11)
	release()
	check(9, 21)
	cloudFree, lanFree = ^uint64(0), ^uint64(0)
	release, err = storage.reserve(cfg.TemporaryDir, maxStagingBytes-7*mib)
	if err != nil {
		t.Fatal(err)
	}
	check(7, 7)
	release()
	cloudFree, lanFree = 0, stagingFreeBytes
	check(0, 0)
	if got := cloud("true"); got != `{"code":-1}` {
		t.Fatal(got)
	}
	storage.available = func(*os.Root) (uint64, error) { return 0, errors.New("stat failed") }
	for range 2 {
		if got := cloud("1"); got != `{"code":-1}` {
			t.Fatal(got)
		}
		if got := lan(); got != `{"err":{"errcode":503,"key":0,"value":"Upload storage unavailable"}}` {
			t.Fatal(got)
		}
		backend.storage = nil
	}
}
