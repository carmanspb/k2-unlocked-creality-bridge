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
	for _, model := range []string{"K2Plus", "K2Pro"} {
		cfg, err = loadConfig("../../packaging/creality-bridge.cfg", model, func(path string) ([]byte, error) {
			switch path {
			case "/sys/class/net/eth0/address":
				return []byte("02:00:00:00:00:01\n"), nil
			case "/etc/k2-unlocked/firmware-version":
				return []byte("1.2.3\n"), nil
			default:
				return nil, os.ErrNotExist
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.LAN.Bind != AutoBind || strings.ReplaceAll(cfg.Printer.Model, " ", "") != model || cfg.Printer.MAC != "020000000001" || cfg.Printer.FirmwareVersion != "1.2.3" {
			t.Fatal("automatic printer settings")
		}
	}
	if cfg.StateDir != "/mnt/UDISK/.k2-unlocked/system/creality-bridge-state" {
		t.Fatal("packaged registration state must stay in private storage")
	}
	if cfg.TemporaryDir != "/mnt/UDISK/.k2-unlocked/scratch/creality-bridge" || cfg.LAN.UploadDir != cfg.TemporaryDir {
		t.Fatalf("unexpected packaged LAN upload directory: %q", cfg.LAN.UploadDir)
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
	cfg, err = loadTestCFG(t, base+"[lan]\nupload_directory=staging/lan\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(cfg.keyDirectory, "staging", "lan"); cfg.LAN.UploadDir != want {
		t.Fatalf("LAN upload directory = %q, want %q", cfg.LAN.UploadDir, want)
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

func TestPrinterIdentityOverrides(t *testing.T) {
	cfg := Config{}
	cfg.printerDefaults("K2Pro", func(path string) ([]byte, error) {
		switch path {
		case "/sys/class/net/wlan0/address":
			return []byte("02:00:00:00:00:02"), nil
		case "/sys/class/net/eth0/address":
			return []byte("02:00:00:00:00:01"), nil
		}
		return nil, os.ErrNotExist
	})
	if cfg.Printer.MAC != "020000000002" || cfg.Printer.Model != "K2 Pro" || cfg.Printer.FirmwareVersion != "K2 Unlocked" {
		t.Fatal("missing Wi-Fi or version fallback")
	}
	original := cfg.Printer
	cfg.printerDefaults("K2Plus", func(string) ([]byte, error) { t.Fatal("explicit identity read from system"); return nil, nil })
	if cfg.Printer != original {
		t.Fatal("identity overwritten")
	}
}
