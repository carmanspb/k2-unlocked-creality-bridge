package registration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadTestCFG(t *testing.T, data string) (Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "creality-bridge.cfg")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err == nil && (cfg.keyDirectory != filepath.Dir(path) || cfg.Cloud.TKFile != "") {
		t.Fatal("key path must follow config")
	}
	return cfg, err
}

func TestCFGTemplates(t *testing.T) {
	cfg, err := LoadConfig("../../config.example.cfg")
	if err != nil || cfg.Printer.CameraPort != 1984 {
		t.Fatalf("example configuration: %v", err)
	}
	data, err := os.ReadFile("../../packaging/creality-bridge.cfg")
	if err != nil {
		t.Fatal(err)
	}
	filled := strings.NewReplacer(
		"model =\n", "model = K2 Pro\n",
		"mac =\n", "mac = 020000000001\n",
		"firmware_version =\n", "firmware_version = 1.0\n",
		"bind =\n", "bind = 192.168.1.2\n",
	).Replace(string(data))
	cfg, err = loadTestCFG(t, filled)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.StateDir != "/mnt/UDISK/.k2-unlocked/system/creality-bridge-state" {
		t.Fatal("packaged registration state must stay in private storage")
	}
	if cfg.LAN.HTTPPort != 8081 || !cfg.LAN.Camera || cfg.Printer.Controls.BackendProfile != "k2-unlocked" {
		t.Fatal("unexpected packaged LAN or backend settings")
	}
}

func TestCFGSettings(t *testing.T) {
	const base = `[bridge]
state_directory=state
[printer]
model=K2 Plus
mac=020000000001
firmware_version=1.1
[printer.controls]
native_cfs=true
[cloud]
region=global
download_hosts=one.example, two.example
`
	cfg, err := loadTestCFG(t, base)
	if err != nil || !cfg.Printer.Controls.NativeCFS || len(cfg.Cloud.DownloadHosts) != 2 || cfg.Cloud.DownloadHosts[1] != "two.example" {
		t.Fatalf("settings: %v", err)
	}
	for _, bad := range []string{"[unknown]", "[cloud]", "region=cn", "unknown=secret", "file_rename=yes", "[lan]\nhttp_port=abc", "[lan]\nbind=8.8.8.8", "[printer.controls]\n-=true", "missing delimiter"} {
		if _, err := loadTestCFG(t, base+bad); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("expected safe error for %q", bad)
		}
	}
}

func TestCFGKeyDiscovery(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{keyDirectory: dir}
	path := func(name string) string { return filepath.Join(dir, name) }
	write := func(name string) {
		t.Helper()
		if err := os.WriteFile(path(name), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("key.tk.bak")
	if err := os.Mkdir(path("nested.tk"), 0700); err != nil {
		t.Fatal(err)
	}
	write("nested.tk/unused.tk")
	if err := os.Symlink(path("key.tk.bak"), path("linked.tk")); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.registrationKeyPath(); err == nil {
		t.Fatal("accepted a non-regular or nested key")
	}
	write("export.TK")
	if got, err := cfg.registrationKeyPath(); err != nil || got != path("export.TK") {
		t.Fatalf("single key: %q, %v", got, err)
	}
	write("other.tk")
	if got, err := cfg.registrationKeyPath(); err == nil || got != "" || !strings.Contains(err.Error(), "multiple") || strings.Contains(err.Error(), "other.tk") {
		t.Fatal("expected ambiguous key rejection without filenames")
	}
}
