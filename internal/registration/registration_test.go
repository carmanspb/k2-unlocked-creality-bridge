package registration

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func newTestConfig(t *testing.T) Config {
	t.Helper()
	dir := t.TempDir()
	cfg := Config{
		Printer:  PrinterConfig{Model: "K2 Plus", MAC: "020000000001", IP: "192.0.2.10", FirmwareVersion: "1.1.8.0"},
		Cloud:    CloudConfig{Region: "global", TKFile: filepath.Join(dir, "device.tk")},
		StateDir: filepath.Join(dir, "state"),
	}
	if err := os.WriteFile(cfg.Cloud.TKFile, []byte("\ufeffExported key\r\nexample.part.key\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestRegisterAndReuse(t *testing.T) {
	cfg, err := loadTestCFG(t, `[bridge]
state_directory = private
[printer]
model = K2 Plus
mac = 020000000001
firmware_version = 1.1.8.0
ip = 192.0.2.10
[cloud]
region = global
`)
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(cfg.keyDirectory, "My printer (2).Tk")
	if err := os.WriteFile(keyPath, []byte("\ufeffExported key\r\nexample.part.key\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		calls++
		if req.URL.String() != "https://api.crealitycloud.com"+importPath || req.Method != http.MethodPost {
			t.Errorf("unexpected registration endpoint or HTTP method")
		}
		if req.Header["__CXY_JWTOKEN_"][0] != "example.part.key" ||
			len(req.Header["__CXY_REQUESTID_"][0]) != 32 {
			t.Errorf("unexpected TK or request ID header")
		}
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if len(body) != 4 || body["mac"] != cfg.Printer.MAC || body["macAddress"] != cfg.Printer.MAC || body["iotType"] != float64(1) || body["deviceName"] != "F008" {
			t.Errorf("unexpected registration payload: %v", body)
		}
		// A second instance must fail before issuing another import.
		if _, err := register(context.Background(), cfg, &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			t.Error("concurrent registration attempted a network request")
			return nil, errors.New("unexpected request")
		})}, nil); err == nil {
			t.Error("concurrent registration acquired the state lock")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(
			`{"code":0,"result":{"tbToken":"issued-test-token","macAddress":"RORU-example","deviceId":"fixture-device","model":"F008"}}`))}, nil
	})}

	var diagnostic ImportDiagnostic
	result, err := register(context.Background(), cfg, client, &diagnostic)
	if err != nil || result != Registered {
		t.Fatalf("first registration: %s, %v", result, err)
	}
	if diagnostic.SentMAC != cfg.Printer.MAC || diagnostic.HTTPStatus != 200 ||
		string(diagnostic.Response) != `{"code":0,"result":{"deviceId":"fixture-device","macAddress":"RORU-example","model":"F008","tbToken":"[redacted]"}}` {
		t.Fatalf("unexpected registration MAC diagnostic: %+v", diagnostic)
	}

	path := filepath.Join(cfg.StateDir, credentialsFile)
	raw, err := os.ReadFile(path)
	var saved credentials
	if err != nil || json.Unmarshal(raw, &saved) != nil || saved.MACMatches == nil || *saved.MACMatches ||
		saved.ModelMatches == nil || !*saved.ModelMatches || strings.Contains(string(raw), "02:00:00:00:00:99") {
		t.Fatal("registration did not preserve sanitized identity comparisons")
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("credentials file permissions: %v", info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), "example.part.key") {
		t.Fatal("failed to read credentials or original TK key was retained")
	}
	if _, err := os.Stat(keyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("imported TK file was not removed")
	}
	cfg.Printer.Model = "F008"
	cfg.Printer.IP = "192.0.2.11"
	result, err = register(context.Background(), cfg, client, nil)
	if err != nil || result != Reused || calls != 1 {
		t.Fatalf("reuse: %s, %v, %d requests", result, err, calls)
	}
	cfg.Printer.MAC = "020000000099"
	if _, err := register(context.Background(), cfg, client, nil); err == nil || calls != 1 {
		t.Fatal("changed identity did not reject reuse without a network request")
	}
}

func TestRejectedRegistrationDoesNotSaveCredentials(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"http error", 403, `private error body`},
		{"cloud rejection", 200, `{"code":3,"message":"private error body"}`},
		{"missing code", 200, `{"result":{"tbToken":"issued"}}`},
		{"missing token", 200, `{"code":0,"result":{}}`},
		{"oversized", 200, strings.Repeat(" ", maxInputSize+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := newTestConfig(t)
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				req.Body.Close()
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}
			if _, err := register(context.Background(), cfg, client, nil); err == nil || strings.Contains(err.Error(), "private error body") {
				t.Fatalf("missing or unsanitized error: %v", err)
			}
			if _, err := os.Stat(filepath.Join(cfg.StateDir, credentialsFile)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("credentials saved after rejection")
			}
		})
	}
}

func TestLoadConfigResolvesRelativePaths(t *testing.T) {
	cfg := newTestConfig(t)
	path := filepath.Join(filepath.Dir(cfg.Cloud.TKFile), "config.json")
	cfg.Cloud.TKFile = "device.tk"
	cfg.StateDir = "state"
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfig(path)
	if err != nil || loaded.Cloud.TKFile != filepath.Join(filepath.Dir(path), "device.tk") ||
		loaded.StateDir != filepath.Join(filepath.Dir(path), "state") {
		t.Fatalf("could not load and resolve relative paths: %v", err)
	}
}

func TestReadTKRejectsAmbiguousOrMalformedFiles(t *testing.T) {
	for _, data := range []string{
		"", "first.part.key\nsecond.part.key", "two words", "{\"key\":\"test\"}", "https://example.invalid/key", "\xff",
	} {
		if _, err := readTK([]byte(data)); err == nil {
			t.Error("invalid TK file was accepted")
		}
	}
}

func TestConfigServicePorts(t *testing.T) {
	for _, port := range []string{":", ":0", ":65536", ":65535", ""} {
		t.Run("port"+port, func(t *testing.T) {
			for _, field := range []string{"moonraker", "media", "camera"} {
				cfg := newTestConfig(t)
				endpoint := "http://[::1]" + port
				switch field {
				case "moonraker":
					cfg.MoonrakerURL = endpoint
				case "media":
					cfg.Printer.MediaBaseURL = endpoint
				case "camera":
					cfg.Printer.CameraBaseURL = endpoint
				}
				valid := cfg.validate() == nil
				if valid != (port == "" || port == ":65535") {
					t.Errorf("%s endpoint validity=%v for port %q", field, valid, port)
				}
			}
		})
	}
}

func TestMediaTokenStoreRestoresOnlyMatchingRegistration(t *testing.T) {
	cfg := Config{StateDir: t.TempDir(), Cloud: CloudConfig{Region: "global"}}
	const registration = "synthetic-registration"
	const media = "synthetic-media-token"
	store := NewMediaTokenStore(cfg, registration)
	if err := store.Save(media); err != nil {
		t.Fatal(err)
	}
	if got := NewMediaTokenStore(cfg, registration).Load(); got != media {
		t.Fatal("matching registration did not restore the media token")
	}
	if got := NewMediaTokenStore(cfg, "other-registration").Load(); got != "" {
		t.Fatal("another registration restored the media token")
	}
	path := filepath.Join(cfg.StateDir, mediaTokenFile)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("media token store permissions: %v, %v", info, err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if store.Load() != "" {
		t.Fatal("public token file was accepted")
	}
}

func TestRegistrationCleanupAndDeletion(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.keyDirectory = filepath.Dir(cfg.Cloud.TKFile)
	path := cfg.Cloud.TKFile
	orig, _ := os.Lstat(path)
	data, _ := os.ReadFile(path)
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if removeImportedKey(path, orig, data) {
		t.Fatal("deleted replacement key")
	}
	cfg.Cloud.TKFile = ""
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) { return nil, errors.New("offline") })}
	if _, err := register(t.Context(), cfg, client, nil); err == nil {
		t.Fatal("unexpected import")
	}
	if st, err := RegistrationStatus(cfg); err != nil || st.Registered || st.KeyStatus != "available" {
		t.Fatal(st, err)
	}
	if err := SaveModes(cfg, Modes{Print: true}); err != nil {
		t.Fatal(err)
	}
	if err := saveCredentials(cfg, modelRegistration{Token: "synthetic"}); err != nil {
		t.Fatal(err)
	}
	if err := writePrivateState(cfg.StateDir, mediaTokenFile, []byte("synthetic")); err != nil {
		t.Fatal(err)
	}
	_, release, err := OpenSession(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	if DeleteRegistration(cfg) == nil {
		t.Fatal("deleted during live session")
	}
	release()
	if err := DeleteRegistration(cfg); err != nil {
		t.Fatal(err)
	}
	if st, err := RegistrationStatus(cfg); err != nil || st.Registered || st.KeyStatus != "available" {
		t.Fatal(st, err)
	}
	if _, err := os.Stat(filepath.Join(cfg.StateDir, mediaTokenFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("media token retained")
	}
	if modes, err := LoadModes(cfg); err != nil || !modes.Print {
		t.Fatal(modes, err)
	}
}

func TestAutomaticMACPreservesExistingCloudIdentity(t *testing.T) {
	cfg := newTestConfig(t)
	registeredMAC := cfg.Printer.MAC
	if err := ensurePrivateDirectory(cfg.StateDir); err != nil {
		t.Fatal(err)
	}
	if err := saveCredentials(cfg, modelRegistration{Token: "synthetic"}); err != nil {
		t.Fatal(err)
	}

	cfg.Printer.MAC = "020000000002"
	if _, _, err := OpenSession(&cfg); err == nil {
		t.Fatal("an explicit MAC mismatch should reject the registration")
	}
	cfg.automaticMAC = true
	if status, err := RegistrationStatus(cfg); err != nil || !status.Registered {
		t.Fatalf("saved registration unavailable: %v, %v", status, err)
	}
	session := cfg
	token, release, err := OpenSession(&session)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if token != "synthetic" || session.Printer.MAC != registeredMAC || cfg.Printer.MAC != "020000000002" {
		t.Fatal("session did not retain the registered MAC independently of the detected hardware MAC")
	}
}
