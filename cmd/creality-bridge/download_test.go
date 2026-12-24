package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"hash/crc64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

type downloadTransport func(*http.Request) (*http.Response, error)

func (fn downloadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func TestCloudDownload(t *testing.T) {
	const gcode = "G28\nG1 X10\n"
	var zipped bytes.Buffer
	gz := gzip.NewWriter(&zipped)
	fmt.Fprint(gz, gcode)
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	corrupt := bytes.Clone(zipped.Bytes())
	corrupt[len(corrupt)-8] ^= 1 // Corrupt the gzip trailer while keeping the outer CRC valid.

	for _, test := range []struct {
		name, filename, source                                             string
		print, badChecksum, attachment, mapped, unknownLength, invalidGzip bool
		invalidMetadata                                                    string
		withoutID, basicTK                                                 bool
		bytes                                                              []byte
	}{
		{name: "TK print", filename: "fixture.gcode", print: true, bytes: []byte(gcode)},
		{name: "TK print without job ID", filename: "fixture.gcode", print: true, withoutID: true, basicTK: true, bytes: []byte(gcode)},
		{name: "basic TK ignores attachment filename", filename: "other.gcode", print: true, basicTK: true, attachment: true,
			source: "/fixture.gcode", bytes: []byte(gcode)},
		{name: "basic TK rejects unknown content length", filename: "other.gcode", print: true, basicTK: true, attachment: true,
			source: "/fixture.gcode", unknownLength: true, invalidMetadata: "missing length", bytes: []byte(gcode)},
		{name: "TK opaque URL with attachment", filename: "fixture.gcode.gz", print: true, attachment: true,
			source: "/object/fixture-key", bytes: zipped.Bytes()},
		{name: "stock gzip upload", filename: "fixture.gcode.gz", unknownLength: true, bytes: zipped.Bytes()},
		{name: "stock checksum mismatch", filename: "fixture.gcode.gz", badChecksum: true, bytes: zipped.Bytes()},
		{name: "TK mapped print", filename: "fixture.gcode", print: true, mapped: true, bytes: []byte(gcode)},
		{name: "stock invalid gzip", filename: "fixture.gcode.gz", invalidGzip: true, bytes: corrupt},
		{name: "stock lengthless print", filename: "fixture.gcode.gz", print: true, attachment: true,
			source: "/object/fixture-key", unknownLength: true, bytes: zipped.Bytes()},
		{name: "stock named attachment print", filename: "fixture.gcode.gz", print: true, attachment: true,
			source: "/alternate.gcode", bytes: zipped.Bytes()},
		{name: "stock lengthless print without checksum", filename: "fixture.gcode.gz", print: true, attachment: true,
			source: "/object/fixture-key", unknownLength: true, invalidMetadata: "missing checksum", bytes: zipped.Bytes()},
		{name: "stock named print with ambiguous attachment", filename: "fixture.gcode.gz", print: true, attachment: true,
			source: "/alternate.gcode", invalidMetadata: "duplicate attachment", bytes: zipped.Bytes()},
		{name: "stock named print with nonlocal attachment", filename: "../fixture.gcode.gz", print: true, attachment: true,
			source: "/alternate.gcode", invalidMetadata: "unsafe filename", bytes: zipped.Bytes()},
	} {
		t.Run(test.name, func(t *testing.T) {
			received := make(chan string, 4)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/server/files/list":
					fmt.Fprint(w, `{"result":[]}`)
				case "/server/files/upload":
					if err := r.ParseMultipartForm(4096); err != nil {
						t.Errorf("multipart: %v", err)
						http.Error(w, "bad multipart", 400)
						return
					}
					defer r.MultipartForm.RemoveAll()
					data, header, err := r.FormFile("file")
					if err != nil {
						t.Errorf("file: %v", err)
						http.Error(w, "missing file", 400)
						return
					}
					defer data.Close()
					body, _ := io.ReadAll(data)
					if header.Filename != "fixture.gcode" || string(body) != gcode || r.FormValue("root") != "gcodes" {
						t.Error("unexpected uploaded G-code")
					}
					received <- "upload"
					w.WriteHeader(http.StatusCreated)
					fmt.Fprint(w, `{"item":{"path":"fixture.gcode","root":"gcodes"}}`)
				case "/printer/objects/query":
					fmt.Fprint(w, `{"result":{"status":{"box":{
						"api_version":1,"api_revision":6,"data_ready":true,"driver_ready":true,"runout_swap_enabled":true,
						"slots":[{"index":16,"external":true}],
						"print_mapping_version":1,"print_info":{"filename":"fixture.gcode","tools":[{"tool":0}]}
					}}}}`)
				case "/printer/gcode/script":
					var body struct{ Script string }
					if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&body) != nil {
						t.Error("invalid mapped-print command")
					}
					received <- body.Script
					fmt.Fprint(w, `{"result":"ok"}`)

				case "/printer/print/start":
					received <- "start"
					fmt.Fprint(w, `{"result":"ok"}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			backend, err := newMoonraker(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			configureTestStorage(t, backend)
			transfers := newCloudTransfers([]string{"files.example.test"}, backend, nil)
			defer transfers.close()
			transfers.client.Transport = downloadTransport(func(r *http.Request) (*http.Response, error) {
				headers := make(http.Header)
				if !test.print || test.attachment {
					headers.Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", test.filename))
					sum := crc64.Checksum(test.bytes, crc64.MakeTable(crc64.ECMA))
					if test.badChecksum {
						sum++
					}
					headers.Set("x-oss-hash-crc64ecma", fmt.Sprint(sum))
				}
				switch test.invalidMetadata {
				case "missing checksum":
					headers.Del("x-oss-hash-crc64ecma")
				case "duplicate attachment":
					headers.Add("Content-Disposition", `attachment; filename="other.gcode"`)
				}
				length := int64(len(test.bytes))
				if test.unknownLength {
					length = -1
				}
				return &http.Response{StatusCode: http.StatusOK, Header: headers,
					Body: io.NopCloser(bytes.NewReader(test.bytes)), ContentLength: length}, nil
			})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if transfers.admit(ctx, "https://blocked.example.test/fixture.gcode", test.print, false, nil) ||
				transfers.admit(ctx, "http://files.example.test/fixture.gcode", test.print, false, nil) ||
				transfers.admit(ctx, "https://files.example.test:8443/fixture.gcode", test.print, false, nil) {
				t.Fatal("accepted URL outside configured HTTPS origin")
			}
			if test.print {
				d := &rpcDispatcher{transfers: transfers, cfg: registration.Config{
					Printer: registration.PrinterConfig{Controls: registration.ControlConfig{NativeCFS: true}},
				}, completed: make(map[string]rpcReply)}
				_, reply, _ := d.dispatch(ctx, requestPrefix+"1", false, []byte(`{"method":"set","params":{"print":"https://files.example.test/fixture.gcode","filamentsList":[{"filamentId":"T1A","cId":"T1B"}]}}`))
				if string(reply) != `{"code":-1}` || transfers.job != nil {
					t.Fatal("unsupported mapping queued a download")
				}
				source := "https://files.example.test/" + test.filename
				if test.source != "" {
					source = "https://files.example.test" + test.source
				}
				mapping := "[]"
				if test.mapped {
					mapping = `[{"filamentId":"T1A","cId":"R1A"}]`
				}
				name, selfTest := "fixture.gcode", 0
				if test.attachment {
					name, selfTest = "", -1
				}
				printID := `,"printId":"fixture-job"`
				if test.withoutID {
					printID = ""
				}
				body := fmt.Sprintf(`{"method":"set","params":{"print":%q,"gcodeName":%q,"enableCfs":1,"enableSelfTest":%d,"filamentsList":%s%s}}`, source, name, selfTest, mapping, printID)
				if test.basicTK {
					body = fmt.Sprintf(`{"method":"set","params":{"print":%q%s}}`, source, printID)
				}
				_, reply, attrs := d.dispatch(ctx, requestPrefix+"2", false, []byte(body))
				validAttrs := len(attrs) == 1 && string(attrs[0]) == `{"printId":"fixture-job"}`
				if test.withoutID {
					validAttrs = len(attrs) == 0
				}
				if string(reply) != `{"code":0}` || !validAttrs {
					t.Fatalf("Cloud print reply=%s attrs=%s", reply, attrs)
				}
			} else if !transfers.admit(ctx, "https://files.example.test/"+test.filename, false, false, nil) {
				t.Fatal("valid transfer not admitted")
			}
			select {
			case <-transfers.job.done:
			case <-ctx.Done():
				t.Fatal("transfer did not finish")
			}
			close(received)
			var actions []string
			for action := range received {
				actions = append(actions, action)
			}
			progress, _ := transfers.downloadProgress()
			want := []string{"upload"}
			wantProgress := 100
			switch {
			case test.badChecksum || test.invalidGzip || test.invalidMetadata != "":
				want, wantProgress = nil, 0
			case test.mapped:
				want = append(want, `BOX_PRINT_INFO FILENAME="fixture.gcode"`, `BOX_PRINT_START FILENAME="fixture.gcode" MAP=0:16`)
			case test.print:
				want = append(want, "start")
			}
			if !slices.Equal(actions, want) || progress != wantProgress {
				t.Fatalf("actions=%v progress=%d, want %v and %d", actions, progress, want, wantProgress)
			}
		})
	}
}

func TestStopCancelsActivePrintDownload(t *testing.T) {
	var transfers *cloudTransfers
	var cancelled atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/printer/print/cancel" {
			t.Error("unexpected Moonraker operation")
		}
		select {
		case <-transfers.job.done:
		default:
			t.Error("Moonraker cancellation arrived before the transfer stopped")
		}
		cancelled.Store(true)
		fmt.Fprint(w, `{"result":"ok"}`)
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	transfers = newCloudTransfers([]string{"files.example.test"}, backend, nil)
	defer transfers.close()
	transfers.client.Transport = downloadTransport(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !transfers.admit(ctx, "https://files.example.test/fixture.gcode", true, false, nil) {
		t.Fatal("transfer not admitted")
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("transfer did not start")
	}
	if transfers.admit(ctx, "https://files.example.test/second.gcode", true, false, nil) {
		t.Fatal("second transfer admitted")
	}
	dispatcher := &rpcDispatcher{backend: backend, transfers: transfers, completed: make(map[string]rpcReply)}
	_, reply, _ := dispatcher.dispatch(ctx, requestPrefix+"1", false, []byte(`{"method":"set","params":{"stop":1}}`))
	if string(reply) != `{"code":0}` || !cancelled.Load() {
		t.Fatalf("unexpected stop reply: %s, Moonraker cancelled=%v", reply, cancelled.Load())
	}
	if progress, available := transfers.downloadProgress(); !available || progress != 0 {
		t.Fatalf("cancelled transfer progress = %d, available = %v", progress, available)
	}
}

func TestCloudDownloadRequiresPublicDNSAnswers(t *testing.T) {
	public := netip.MustParseAddr("8.8.8.8")
	if !publicDownloadAddresses([]netip.Addr{public, netip.MustParseAddr("2001:4860:4860::8888")}) ||
		publicDownloadAddresses(nil) {
		t.Fatal("unexpected public or empty DNS policy result")
	}
	for _, blocked := range []string{"127.0.0.1", "::1", "10.0.0.1", "::ffff:10.0.0.1", "100.64.0.1", "fe80::1", "fc00::1"} {
		if publicDownloadAddresses([]netip.Addr{public, netip.MustParseAddr(blocked)}) {
			t.Fatalf("mixed DNS answer was accepted with %s", blocked)
		}
	}
}

func TestTKPrintRejectsInvalidURLBeforeTransfer(t *testing.T) {
	dispatcher := &rpcDispatcher{
		transfers: newCloudTransfers([]string{"files.example.test"}, &moonraker{}, nil),
		completed: make(map[string]rpcReply),
	}
	defer dispatcher.transfers.close()
	for i, source := range []string{
		"https://files.example.test/clip.mp4",
		"https://files.example.test/part%2Ffixture.gcode",
		"https://files.example.test/fixture.gcode?invalid=%zz",
		"https://files.example.test/fixture.gcode#",
		"https://files.example.test/fixture.gcode/",
	} {
		body, _ := json.Marshal(map[string]any{"method": "set", "params": map[string]string{"print": source}})
		_, reply, attrs := dispatcher.dispatch(context.Background(), fmt.Sprintf("%s%d", requestPrefix, i+1), false, body)
		if string(reply) != `{"code":-1}` || len(attrs) != 0 || dispatcher.transfers.job != nil {
			t.Fatalf("invalid source admitted at step %d: %s", i, reply)
		}
	}
	if !validTKPrintURL("https://files.example.test/fixture%20part.gcode.gz?example=1") {
		t.Fatal("valid encoded TK filename was rejected")
	}
}
