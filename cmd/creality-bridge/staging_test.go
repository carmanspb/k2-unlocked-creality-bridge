package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"hash/crc64"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func testTransferStorage(t *testing.T, directory string) *transferStorage {
	t.Helper()
	if directory == "" {
		directory = t.TempDir()
	}
	storage, err := openTransferStorage(registration.Config{TemporaryDir: directory, LAN: registration.LANConfig{UploadDir: directory}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(storage.close)
	return storage
}

func configureTestStorage(t *testing.T, backend *moonraker) {
	t.Helper()
	backend.temporaryDirectory = t.TempDir()
	backend.storage = testTransferStorage(t, backend.temporaryDirectory)
}

func TestTemporaryStorageOwnsCleanupAndBudget(t *testing.T) {
	directory := t.TempDir()
	stale := filepath.Join(directory, "k2-cloud-payload-old")
	preserved := filepath.Join(directory, "credentials.json")
	for _, name := range []string{stale, preserved} {
		if err := os.WriteFile(name, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	storage := testTransferStorage(t, directory)
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale file survived: %v", err)
	}
	if _, err := os.Stat(preserved); err != nil {
		t.Fatal(err)
	}
	active, err := storage.create(directory, "k2-cloud-payload-")
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	defer os.Remove(active.Name())
	cfg := registration.Config{TemporaryDir: directory, LAN: registration.LANConfig{UploadDir: directory}}
	if other, err := openTransferStorage(cfg); err == nil {
		other.close()
		t.Fatal("second process acquired active staging")
	}
	if _, err := os.Stat(active.Name()); err != nil {
		t.Fatalf("second process removed active file: %v", err)
	}
	storage.close()
	restarted, err := openTransferStorage(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.close()
	if _, err := os.Stat(active.Name()); !os.IsNotExist(err) {
		t.Fatalf("restart did not clean old staging: %v", err)
	}
}

func TestTemporaryStorageBoundsReservations(t *testing.T) {
	directory := t.TempDir()
	storage := testTransferStorage(t, directory)
	storage.limit = 1024
	release, err := storage.reserve(directory, 768)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := storage.reserve(directory, 512); err == nil {
		t.Fatal("aggregate limit exceeded")
	}
	release()
	release()
	if storage.reserved != 0 {
		t.Fatalf("reservation leaked: %d", storage.reserved)
	}
	release, err = storage.reserve(directory, 1024)
	if err != nil {
		t.Fatal(err)
	}
	release()
}

func TestTemporaryStorageNeverFallsBackToSystemTemp(t *testing.T) {
	var storage *transferStorage
	if _, err := storage.reserve("", 1); err == nil {
		t.Fatal("missing configured storage accepted")
	}
	if _, err := storage.create("", "k2-cloud-payload-"); err == nil {
		t.Fatal("fell back to system temp")
	}
}

func TestTemporaryStorageRespectsLowSpace(t *testing.T) {
	directory := t.TempDir()
	storage := testTransferStorage(t, directory)
	storage.available = func(*os.Root) (uint64, error) { return stagingFreeBytes + 100*1024*1024, nil }
	release, err := storage.reserve(directory, 1024*1024)
	if err != nil {
		t.Fatalf("small upload rejected: %v", err)
	}
	defer release()
	if _, err := storage.reserve(directory, 100*1024*1024); err == nil {
		t.Fatal("low-space transfer admitted")
	}
}

func TestCloudDownloadUsesConfiguredStaging(t *testing.T) {
	backend, _ := newMoonraker("http://backend.invalid")
	configureTestStorage(t, backend)
	systemTemp := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(systemTemp, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", systemTemp)
	const payload = "G1 X1\n"
	compressed := compressedFixture(t, payload)
	var held int64
	backend.client.Transport = stagingFootprintTransport(t, backend, &held)
	transfers := newCloudTransfers(nil, backend, nil)
	defer transfers.close()
	transfers.client.Transport = downloadTransport(func(*http.Request) (*http.Response, error) {
		headers := make(http.Header)
		headers.Set("Content-Disposition", `attachment; filename="fixture.gcode.gz"`)
		headers.Set("x-oss-hash-crc64ecma", fmt.Sprint(crc64.Checksum(compressed.Bytes(), crc64.MakeTable(crc64.ECMA))))
		return &http.Response{StatusCode: 200, Header: headers, ContentLength: int64(compressed.Len()), Body: io.NopCloser(bytes.NewReader(compressed.Bytes()))}, nil
	})
	source, _ := url.Parse("https://fixture.invalid/fixture.gcode.gz")
	if err := transfers.transfer(t.Context(), &cloudDownload{url: source}); err != nil {
		t.Fatal(err)
	}
	if held != int64(compressed.Len()+len(payload)) {
		t.Fatalf("incorrect configured staging footprint: %d", held)
	}
	if backend.storage.reserved != 0 {
		t.Fatal("download leaked reservation")
	}
	files, _ := filepath.Glob(filepath.Join(backend.temporaryDirectory, "k2-cloud-*"))
	if len(files) != 0 {
		t.Fatalf("download left staging files: %v", files)
	}
}

func stagingFootprintTransport(t *testing.T, backend *moonraker, held *int64) http.RoundTripper {
	t.Helper()
	return downloadTransport(func(r *http.Request) (*http.Response, error) {
		body := `{"result":[]}`
		if r.URL.Path == "/server/files/upload" {
			files, err := filepath.Glob(filepath.Join(backend.temporaryDirectory, "k2-cloud-*"))
			if err != nil {
				t.Error(err)
			}
			for _, file := range files {
				info, err := os.Stat(file)
				if err != nil {
					t.Error(err)
					continue
				}
				*held += info.Size()
			}
			body = `{"item":{"root":"gcodes","path":"fixture.gcode"}}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
}

func compressedFixture(t *testing.T, payload string) bytes.Buffer {
	t.Helper()
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := io.WriteString(writer, payload); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return compressed
}

func TestTemporaryStorageSurvivesManagedBackendRelease(t *testing.T) {
	directory := t.TempDir()
	storage := testTransferStorage(t, directory)
	bridge := managedBridge{storage: storage, backend: &moonraker{client: &http.Client{}}}
	bridge.releaseIdle()
	if bridge.backend != nil {
		t.Fatal("idle backend retained")
	}
	release, err := storage.reserve(directory, 1)
	if err != nil {
		t.Fatalf("mode-off released process storage: %v", err)
	}
	release()
	cfg := registration.Config{TemporaryDir: directory, LAN: registration.LANConfig{UploadDir: directory}}
	if second, err := openTransferStorage(cfg); err == nil {
		second.close()
		t.Fatal("mode-off released staging lock")
	}
}

func TestTemporaryStorageSupportsCustomDirectoriesAndAliases(t *testing.T) {
	directory, custom := t.TempDir(), t.TempDir()
	cfg := registration.Config{TemporaryDir: directory, LAN: registration.LANConfig{UploadDir: custom}}
	storage, err := openTransferStorage(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(storage.owned) != 2 {
		t.Fatal("custom directory not independently locked")
	}
	storage.close()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(directory, alias); err != nil {
		t.Fatal(err)
	}
	cfg.LAN.UploadDir = alias
	storage, err = openTransferStorage(cfg)
	if err != nil {
		t.Fatalf("same directory through alias rejected: %v", err)
	}
	defer storage.close()
	if len(storage.owned) != 1 {
		t.Fatal("alias acquired duplicate directory lock")
	}
	release, err := storage.reserve(alias, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	file, err := storage.create(alias, "creality-lan-gcode-")
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
	storage.remove(alias, file)
}

func TestTemporaryStorageUsesRetainedDirectoryAfterRename(t *testing.T) {
	parent := t.TempDir()
	directory, moved := filepath.Join(parent, "scratch"), filepath.Join(parent, "moved")
	storage := testTransferStorage(t, directory)
	if err := os.Rename(directory, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	release, err := storage.reserve(directory, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	file, err := storage.create(directory, "k2-cloud-payload-")
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
	entries, _ := os.ReadDir(directory)
	if len(entries) != 0 {
		t.Fatal("staging escaped into an unlocked replacement directory")
	}
	original := filepath.Join(moved, filepath.Base(file.Name()))
	if _, err := os.Stat(original); err != nil {
		t.Fatal(err)
	}
	storage.remove(directory, file)
	if _, err := os.Stat(original); !os.IsNotExist(err) {
		t.Fatalf("root-relative removal failed: %v", err)
	}
}
