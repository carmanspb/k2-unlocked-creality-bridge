package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func TestMappedDownloadAgainstPrinterEmulator(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("Python 3 is required for the printer emulator")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	args := []string{"-m", "development_tools.printer_emulator", "--port", "0", "--tick-seconds", "0.1",
		"--log-directory", filepath.Join(dir, "emulator")}
	cfg := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfg, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	args = append(args, "--config", cfg)
	command := exec.CommandContext(ctx, python, args...)
	command.Dir = "../.."
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		_ = command.Wait()
	}()
	var endpoint struct {
		URL   string `json:"moonraker_url"`
		Media string
	}
	if err := json.NewDecoder(bufio.NewReader(output)).Decode(&endpoint); err != nil {
		t.Fatalf("emulator did not report its endpoint: %v", err)
	}
	backend, err := newMoonraker(endpoint.URL)
	if err != nil {
		t.Fatal(err)
	}
	media := httptest.NewServer(backend.serveMedia("timelapse"))
	defer media.Close()
	endpoint.Media = media.URL
	configureTestStorage(t, backend)
	transfers := newCloudTransfers([]string{"files.example.invalid"}, backend, nil)
	defer transfers.close()
	transfers.client.Transport = downloadTransport(func(*http.Request) (*http.Response, error) {
		const gcode = "G28\n; filament used [mm] = 100, 12.5\n; filament_colour = #FF0000;#0000FF\n; filament_type = PLA;ABS\n"
		return &http.Response{StatusCode: http.StatusOK, ContentLength: int64(len(gcode)),
			Body: io.NopCloser(strings.NewReader(gcode))}, nil
	})
	dispatcher := &rpcDispatcher{
		backend: backend, transfers: transfers, completed: make(map[string]rpcReply),
		cfg: registration.Config{Printer: registration.PrinterConfig{Controls: registration.ControlConfig{NativeCFS: true}}},
	}
	if endpoint.Media != "" {
		dispatcher.cfg.Printer.MediaBaseURL = endpoint.Media
		t.Run("local file thumbnails", func(t *testing.T) {
			_, reply, attrs := dispatcher.dispatch(ctx, requestPrefix+"37", false,
				[]byte(`{"method":"get","params":{"reqGcodeFile":0}}`))
			var catalog struct {
				Code  *int
				Files []struct {
					Name      string
					Thumbnail string `json:"cxy_thumbnail"`
				} `json:"pFileList"`
			}
			if json.Unmarshal(reply, &catalog) != nil || catalog.Code == nil || *catalog.Code != 0 ||
				len(catalog.Files) != 3 || len(attrs) != 2 {
				t.Fatalf("unexpected file catalog: %s", reply)
			}
			gcode, err := backend.client.Get(endpoint.Media + "/gcodes/fixture_cube.gcode")
			if err != nil {
				t.Fatal(err)
			}
			program, err := io.ReadAll(gcode.Body)
			gcode.Body.Close()
			if err != nil || gcode.StatusCode != http.StatusOK || !bytes.HasSuffix(program, []byte("G28\n")) {
				t.Fatalf("unexpected G-code download: HTTP %d, %v", gcode.StatusCode, err)
			}
			legacyURL := endpoint.Media + "/downloads/thumbnail/humbnail%2F%2Fmnt%2FUDISK%2Fcreality%2Flocal_gcode%2Foriginal%2Ffixture_cube.png"
			legacyResponse, legacyErr := backend.client.Get(legacyURL)
			if legacyErr != nil {
				t.Fatal(legacyErr)
			}
			legacyResponse.Body.Close()
			if legacyResponse.StatusCode != http.StatusOK || legacyResponse.Header.Get("Content-Type") != "image/png" {
				t.Fatalf("encoded legacy thumbnail route returned %d", legacyResponse.StatusCode)
			}

			for _, file := range catalog.Files {
				if !strings.HasPrefix(file.Thumbnail, endpoint.Media+"/gcodes/") {
					t.Fatalf("missing emulator thumbnail for %s", file.Name)
				}
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, file.Thumbnail, nil)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := backend.client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				var signature [8]byte
				_, err = io.ReadFull(resp.Body, signature[:])
				resp.Body.Close()
				if err != nil || resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/png" ||
					string(signature[:]) != "\x89PNG\r\n\x1a\n" {
					t.Fatalf("invalid thumbnail for %s: HTTP %d, %v", file.Name, resp.StatusCode, err)
				}
			}

			dispatcher.cfg.Cloud.FileRename = true
			defer func() { dispatcher.cfg.Cloud.FileRename = false }()
			_, reply, attrs = dispatcher.dispatch(ctx, requestPrefix+"141", false,
				[]byte(`{"method":"set","params":{"opGcodeFile":"renamebox:/local:fixture_multicolor.gcode:renamed + fixture.gcode"}}`))
			if string(reply) != `{"code":0}` || len(attrs) != 1 {
				t.Fatalf("rename returned %s, attributes=%q", reply, attrs)
			}
			_, reply, _ = dispatcher.dispatch(ctx, requestPrefix+"142", false,
				[]byte(`{"method":"get","params":{"reqGcodeFile":0}}`))
			if json.Unmarshal(reply, &catalog) != nil || len(catalog.Files) != 3 || strings.Contains(string(reply), `"name":"fixture_multicolor.gcode"`) {
				t.Fatalf("catalog did not reflect rename: %s", reply)
			}
			for _, file := range catalog.Files {
				if file.Name != "renamed + fixture.gcode" {
					continue
				}
				if file.Thumbnail != endpoint.Media+"/gcodes/.thumbs/fixture_multicolor-128x128.png" {
					t.Fatalf("renamed file lost its original image: %+v", file)
				}
				route := endpoint.Media + "/downloads/thumbnail/" + percentEncode(cloudStockThumbnailPath(file.Name))
				response, err := backend.client.Get(route)
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				var signature [8]byte
				if _, err := io.ReadFull(response.Body, signature[:]); err != nil || response.StatusCode != http.StatusOK ||
					response.Header.Get("Content-Type") != "image/png" || string(signature[:]) != "\x89PNG\r\n\x1a\n" {
					t.Fatalf("renamed mobile thumbnail returned HTTP %d: %v", response.StatusCode, err)
				}
				return
			}
			t.Fatal("renamed file missing from refreshed catalog")
		})
		t.Run("timelapse media", func(t *testing.T) {
			checkConfig := dispatcher.cfg
			checkConfig.MoonrakerURL = endpoint.URL
			checkConfig.Printer.TimelapseRoot = "timelapse"
			if err := checkMoonraker(ctx, checkConfig); err != nil {
				t.Fatalf("valid timelapse root failed backend check: %v", err)
			}
			checkConfig.Printer.TimelapseRoot = "missing"
			if err := checkMoonraker(ctx, checkConfig); err == nil {
				t.Fatal("backend check accepted a missing timelapse root")
			}
			dispatcher.cfg.Printer.TimelapseRoot = "timelapse"
			request := []byte(`{"method":"get","params":{"getElapseInfor":1,"pageNo":1}}`)
			_, reply, _ := dispatcher.dispatch(ctx, requestPrefix+"38", false, request)
			var history struct {
				Content []struct {
					PrintID, GcodeName, Start, End string
					Elapsefiles                    []struct {
						File, Thumbnail, Preview string
						Size                     int64
						CxyThumbnail             string `json:"cxy_thumbnail"`
					}
				}
			}
			if json.Unmarshal(reply, &history) != nil || len(history.Content) != 1 || len(history.Content[0].Elapsefiles) != 1 {
				t.Fatalf("unexpected timelapse history: %s", reply)
			}
			job := history.Content[0]
			if job.PrintID != "0123456789abcdef01234567" || job.GcodeName != "Fixture cube" ||
				job.Start != "2026-11-28_12-00-00" || job.End != "2026-11-28_12-02-00" {
				t.Fatalf("timelapse job metadata did not match the reference: %s", reply)
			}
			clip := job.Elapsefiles[0]
			if clip.Thumbnail != "/mnt/UDISK/creality/local_gcode/original/fixture_cube.png" || clip.Preview != clip.Thumbnail {
				t.Fatalf("unexpected app timelapse preview: %+v", clip)
			}
			if clip.File != endpoint.Media+"/fixture_timelapse.mp4" {
				t.Fatalf("unexpected app timelapse URL: %s", clip.File)
			}
			var fullClip []byte
			for _, item := range []struct {
				method, url, mediaType, byteRange string
				status                            int
			}{
				{http.MethodGet, clip.CxyThumbnail, "image/png", "", http.StatusOK},
				{http.MethodHead, clip.File, "video/mp4", "", http.StatusOK},
				{http.MethodGet, clip.File, "video/mp4", "", http.StatusOK},
				{http.MethodGet, endpoint.Media + "/downloads/video/fixture_timelapse.mp4", "video/mp4", "", http.StatusOK},
				{http.MethodGet, clip.File, "video/mp4", "bytes=0-15", http.StatusPartialContent},
			} {
				req, err := http.NewRequestWithContext(ctx, item.method, item.url, nil)
				if err != nil {
					t.Fatal(err)
				}
				if item.byteRange != "" {
					req.Header.Set("Range", item.byteRange)
				}
				resp, err := backend.client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024+1))
				resp.Body.Close()
				if err != nil || resp.StatusCode != item.status || resp.Header.Get("Content-Type") != item.mediaType ||
					resp.Header.Get("Accept-Ranges") != "bytes" || resp.Header.Get("Access-Control-Allow-Origin") != "*" {
					t.Fatalf("unexpected %s %s response: HTTP %d, %v", item.method, item.mediaType, resp.StatusCode, err)
				}
				switch {
				case item.method == http.MethodHead:
					if resp.ContentLength != clip.Size || len(data) != 0 {
						t.Fatalf("HEAD returned length=%d and %d body bytes, want length=%d", resp.ContentLength, len(data), clip.Size)
					}
				case item.byteRange != "":
					if resp.ContentLength != 16 || resp.Header.Get("Content-Range") != fmt.Sprintf("bytes 0-15/%d", clip.Size) ||
						!bytes.Equal(data, fullClip[:16]) {
						t.Fatal("range response did not match the first 16 bytes of the advertised clip")
					}
				case item.mediaType == "video/mp4":
					if len(data) < 16 || int64(len(data)) != clip.Size || resp.ContentLength != clip.Size ||
						string(data[4:8]) != "ftyp" {
						t.Fatal("full clip did not match its advertised MP4 type and size")
					}
					fullClip = data
				case len(data) < 8 || string(data[:8]) != "\x89PNG\r\n\x1a\n":
					t.Fatal("cover did not contain a PNG signature")
				}
			}
			remove := fmt.Sprintf(`{"method":"set","params":{"ctrlVideoFiles":{"cmd":"remove","printId":%q,"file":%q}}}`,
				history.Content[0].PrintID, clip.File)
			_, reply, _ = dispatcher.dispatch(ctx, requestPrefix+"39", false, []byte(remove))
			if string(reply) != `{"code":0}` {
				t.Fatalf("timelapse removal returned %s", reply)
			}
			_, reply, _ = dispatcher.dispatch(ctx, requestPrefix+"40", false, request)
			if json.Unmarshal(reply, &history) != nil || history.Content == nil || len(history.Content) != 0 {
				t.Fatalf("unexpected history after removal: %s", reply)
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, clip.File, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := backend.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound {
				t.Fatalf("removed clip still served: HTTP %d", resp.StatusCode)
			}
		})
	}

	_, details, _ := dispatcher.dispatch(ctx, requestPrefix+"41", false, []byte(`{"method":"get","params":{"queryParseGCode":"/local/fixture_benchy.gcode"}}`))
	var preparation struct {
		Code                  int
		FilamentsList         json.RawMessage
		FilamentColorUsedList json.RawMessage
	}
	if json.Unmarshal(details, &preparation) != nil || preparation.Code != 0 ||
		string(preparation.FilamentsList) != `[{"cId":"T1A","filamentId":"1","filamentType":"PLA","filamentsColor":"#FFFF0000"}]` ||
		string(preparation.FilamentColorUsedList) != `[1200]` {
		t.Fatalf("unexpected preparation mapping: %s", details)
	}

	_, reply, _ := dispatcher.dispatch(ctx, requestPrefix+"42", false, []byte(`{
		"method":"set","params":{"print":"https://files.example.invalid/downloaded.gcode","enableCfs":1,
		"filamentsList":[{"filamentId":"1","cId":"R1A"},{"filamentId":"T1B","cId":"T1B"}]}}`))
	if string(reply) != `{"code":0}` {
		t.Fatalf("download was not admitted: %s", reply)
	}
	select {
	case <-transfers.job.done:
	case <-ctx.Done():
		t.Fatal("download did not finish")
	}
	attrs, _, err := snapshot(ctx, backend, "", dispatcher.cfg.Printer.Controls)
	progress, _ := transfers.downloadProgress()
	if err != nil || attrs["state"] != 1 || attrs["print"] != "downloaded.gcode" ||
		progress != 100 {
		t.Fatalf("downloaded print did not start: progress=%d error=%v status=%v", progress, err, attrs)
	}
	var legacy struct {
		MaterialBoxs []struct {
			ID             int
			Humidity, Temp *float64
			Materials      []struct {
				ID      int
				Color   string
				Percent *int
			}
		}
	}
	wire, err := json.Marshal(attrs["boxsInfo"])
	if err != nil || json.Unmarshal(wire, &legacy) != nil || len(legacy.MaterialBoxs) != 1 {
		t.Fatalf("missing Cloud material box status: %s", wire)
	}
	box := legacy.MaterialBoxs[0]
	if box.ID != 1 || box.Humidity == nil || box.Temp == nil || len(box.Materials) != 4 ||
		box.Materials[0].ID != 0 || !strings.HasPrefix(box.Materials[0].Color, "#0") || box.Materials[0].Percent == nil {
		t.Fatalf("unexpected Cloud material box fields: %s", wire)
	}

	rack, _ := attrs["rackFilament"].(map[string]any)
	if rack["selected"] != true {
		t.Fatal("mapped print did not select the external holder")
	}
	controls := &dispatcher.cfg.Printer.Controls
	controls.MaxSpeedPercent, controls.MaxFlowPercent = 200, 150
	dispatcher.cfg.ChamberHeater = "heater_generic chamber_heater"
	for index, body := range []string{
		`{"method":"set","params":{"setFeedratePct":110}}`,
		`{"method":"set","params":{"setFlowratePct":105}}`,
		`{"method":"set","params":{"nozzleTemp2":215}}`,
		`{"method":"set","params":{"bedTemp2":62}}`,
		`{"method":"set","params":{"boxTemp2":42}}`,
	} {
		_, reply, _ := dispatcher.dispatch(ctx, fmt.Sprintf("%s%d", requestPrefix, 50+index), false, []byte(body))
		if string(reply) != `{"code":0}` {
			t.Fatalf("setting %s returned %s", body, reply)
		}
	}
	attrs, telemetry, err := snapshot(ctx, backend, dispatcher.cfg.ChamberHeater, *controls)
	if err != nil || attrs["nozzleTemp2"] != 215 || attrs["bedTemp2"] != 62 || attrs["boxTemp2"] != 42 || telemetry["curFeedratePct"] != 110 || telemetry["curFlowratePct"] != 105 || !strings.HasPrefix(fmt.Sprint(attrs["curPosition"]), "X:") {
		t.Fatalf("unexpected readback without a fan profile: attributes=%v telemetry=%v error=%v", attrs, telemetry, err)
	}
	controls.PeripheralProfile = "stock-k2"
	if endpoint.Media != "" {
		preview, _, err := snapshot(ctx, backend, "", *controls)
		if err != nil || preview["printFileImg"] != "fixture_cube.png" {
			t.Fatalf("expected the PC fallback image for a job without a thumbnail: %v, %v", preview["printFileImg"], err)
		}
	}
	for index, body := range []string{
		`{"method":"set","params":{"modelFanPct":50}}`,
		`{"method":"set","params":{"caseFanPct":70}}`,
		`{"method":"set","params":{"auxiliaryFanPct":30}}`,
		`{"method":"set","params":{"led":0}}`,
	} {
		_, reply, _ := dispatcher.dispatch(ctx, fmt.Sprintf("%s%d", requestPrefix, 60+index), false, []byte(body))
		if string(reply) != `{"code":0}` {
			t.Fatalf("setting %s returned %s", body, reply)
		}
	}
	attrs, _, err = snapshot(ctx, backend, "", *controls)
	if err != nil || attrs["modelFanPct"] != 50 || attrs["caseFanPct"] != 70 ||
		attrs["auxiliaryFanPct"] != 30 || attrs["led_state"] != 0 {
		t.Fatalf("unexpected fan and LED readback: attributes=%v error=%v", attrs, err)
	}

	for i, command := range []string{
		`{"method":"set","params":{"cAutoFeed":1}}`,
		`{"method":"set","params":{"cSelfTest":1}}`,
	} {
		_, reply, _ := dispatcher.dispatch(ctx, fmt.Sprintf("%s%d", requestPrefix, 90+i), false, []byte(command))
		if string(reply) != `{"code":0}` {
			t.Fatalf("preloading settings rejected: %s", reply)
		}
	}
	attrs, _, err = snapshot(ctx, backend, "", *controls)
	if err != nil || attrs["cAutoFeed"] != 1 || attrs["cSelfTest"] != 1 || attrs["cAutoUpdateFilament"] != 0 {
		t.Fatalf("CFS settings missing from periodic attributes: %v", err)
	}

	_, reply, _ = dispatcher.dispatch(ctx, requestPrefix+"92", false, []byte(`{"method":"get","params":{"cfsInfo":1}}`))
	// cfsName is a string, so read only the numeric settings of interest.
	var readback struct {
		Result struct {
			CAutoFeed, CSelfTest int
			CAutoUpdateFilament  *int
		}
	}
	if json.Unmarshal(reply, &readback) != nil || readback.Result.CAutoFeed != 1 ||
		readback.Result.CSelfTest != 1 || readback.Result.CAutoUpdateFilament == nil || *readback.Result.CAutoUpdateFilament != 0 {
		t.Fatalf("unexpected CFS settings readback: %s", reply)
	}

	controls.PeripheralProfile = "native-k2"
	for i, step := range []struct {
		key                       string
		value, insertion, startup int
	}{
		{"cAutoFeed", 1, 1, 0},
		{"cSelfTest", 1, 1, 1},
		{"cAutoFeed", 0, 0, 1},
		{"cSelfTest", 0, 0, 0},
	} {
		command := fmt.Sprintf(`{"method":"set","params":{%q:%d}}`, step.key, step.value)
		_, reply, _ := dispatcher.dispatch(ctx, fmt.Sprintf("%s%d", requestPrefix, 100+i*2), false, []byte(command))
		if string(reply) != `{"code":0}` {
			t.Fatalf("native RFID setting rejected: %s", reply)
		}
		attrs, _, err := snapshot(ctx, backend, "", *controls)
		if err != nil || attrs["cAutoFeed"] != step.insertion || attrs["cSelfTest"] != step.startup {
			t.Fatalf("unexpected native RFID status: %v, %v", attrs, err)
		}
		_, reply, _ = dispatcher.dispatch(ctx, fmt.Sprintf("%s%d", requestPrefix, 101+i*2), false, []byte(`{"method":"get","params":{"cfsInfo":1}}`))
		var readback struct{ Result map[string]json.RawMessage }
		if json.Unmarshal(reply, &readback) != nil ||
			string(readback.Result["cAutoFeed"]) != strconv.Itoa(step.insertion) ||
			string(readback.Result["cSelfTest"]) != strconv.Itoa(step.startup) {
			t.Fatalf("unexpected native cfsInfo reply: %s", reply)
		}
	}
	controls.PeripheralProfile = "stock-k2"

	for index, step := range []struct {
		request string
		state   int
	}{
		{`{"method":"set","params":{"pause":1}}`, 5},
		{`{"method":"set","params":{"pause":0}}`, 1},
		{`{"method":"set","params":{"stop":1}}`, 4},
	} {
		_, reply, _ := dispatcher.dispatch(ctx, fmt.Sprintf("%s%d", requestPrefix, 43+index), false, []byte(step.request))
		if string(reply) != `{"code":0}` {
			t.Fatalf("print control %s returned %s", step.request, reply)
		}
		attrs, _, err := snapshot(ctx, backend, "", dispatcher.cfg.Printer.Controls)
		if err != nil || attrs["state"] != step.state {
			t.Fatalf("print control %s: state=%v, want %d, error=%v", step.request, attrs["state"], step.state, err)
		}
	}
	for index, body := range []string{
		`{"method":"set","params":{"autoRefill":0}}`,
		`{"method":"set","params":{"cId":"R1A","cBrandName":"Fixture maker","name":"Blue PLA","filamentType":"PLA","filamentsColor":"#FF3366FF","nozzleTempMin":"205","nozzleTempMax":"225","cPressureAdvance":"0.05"}}`,
		`{"method":"set","params":{"cId":"T1B","cRFIDRefresh":1}}`,
	} {
		_, reply, _ := dispatcher.dispatch(ctx, fmt.Sprintf("%s%d", requestPrefix, 70+index), false, []byte(body))
		if string(reply) != `{"code":0}` {
			t.Fatalf("CFS operation %s returned %s", body, reply)
		}
	}
	_, reply, _ = dispatcher.dispatch(ctx, requestPrefix+"73", false, []byte(`{"method":"get","params":{"cfsList":1}}`))
	var inventory struct {
		AutoRefill   *int
		CFSName      string
		SameMaterial json.RawMessage `json:"same_material"`
		RackFilament struct {
			RFIDState *int
			CID       string
			Name      string
			Brand     string `json:"cBrandName"`
			Color     string `json:"filamentsColor"`
		}
		CFSList []struct {
			Humidity          *int
			DrierState        *int
			MaterialBinStatus []map[string]int
			PortList          []struct {
				CID   string
				State *int
			}
		}
	}
	if err := json.Unmarshal(reply, &inventory); err != nil || inventory.AutoRefill == nil || *inventory.AutoRefill != 0 ||
		inventory.CFSName != "MF003" || inventory.RackFilament.RFIDState == nil || *inventory.RackFilament.RFIDState != 1 ||
		string(inventory.SameMaterial) != `[["PLA","#FFFF0000",["T1A","T1D"],"PLA"]]` ||
		inventory.RackFilament.CID != "R1A" || inventory.RackFilament.Name != "" ||
		inventory.RackFilament.Brand != "" || inventory.RackFilament.Color != "#FF3366FF" ||
		len(inventory.CFSList) != 1 || inventory.CFSList[0].Humidity == nil ||
		inventory.CFSList[0].DrierState == nil || len(inventory.CFSList[0].MaterialBinStatus) != 1 ||
		inventory.CFSList[0].MaterialBinStatus[0]["dryAndHumidity"] != *inventory.CFSList[0].Humidity ||
		len(inventory.CFSList[0].PortList) != 4 || inventory.CFSList[0].PortList[1].CID != "T1B" ||
		inventory.CFSList[0].PortList[1].State == nil || *inventory.CFSList[0].PortList[1].State != 1 {
		t.Fatalf("unexpected CFS readback: %s", reply)
	}

	_, detail, _ := dispatcher.dispatch(ctx, requestPrefix+"94", false, []byte(`{"method":"get","params":{"cId":"R1A"}}`))
	var material struct {
		NozzleTempMin, NozzleTempMax, CPressureAdvance string
		Name                                           string
		Brand                                          string `json:"cBrandName"`
		EditStatus                                     int
	}
	if json.Unmarshal(detail, &material) != nil || material.NozzleTempMin != "205" || material.NozzleTempMax != "225" ||
		material.CPressureAdvance != "0.05" || material.EditStatus != 1 ||
		material.Name != "Blue PLA" || material.Brand != "Fixture maker" {
		t.Fatalf("CFS edit screen metadata did not round-trip: %s", detail)
	}

	for index, step := range []struct {
		feed, active int
		slot         string
		selected     bool
	}{
		{1, 1, "T1B", true},
		{0, 11, "T1B", false},
		{1, 1, "T0A", true},
		{0, 11, "R1A", false},
	} {
		request := fmt.Sprintf(`{"method":"set","params":{"feed":%d,"cId":%q,"feedStateTemp2":210}}`, step.feed, step.slot)
		_, reply, _ := dispatcher.dispatch(ctx, fmt.Sprintf("%s%d", requestPrefix, 74+index), false, []byte(request))
		if string(reply) != `{"code":0}` {
			t.Fatalf("filament command %d returned %s", step.feed, reply)
		}
		activeSeen, verified := false, false
		ticker := time.NewTicker(100 * time.Millisecond)
		operationCtx, finish := context.WithTimeout(ctx, 5*time.Second)
		for operationCtx.Err() == nil {
			attrs, _, err := snapshot(operationCtx, backend, "", *controls)
			if err == nil {
				state := attrs["feedState"]
				activeSeen = activeSeen || (state == step.active && attrs["feedStateProgress"] == 0 && attrs["feedStateTemp2"] == 210)
				if activeSeen && state == 0 {
					var port map[string]any
					expectedSlot := step.slot
					if step.slot == "T1B" {
						boxes, _ := attrs["cfsList"].([]map[string]any)
						if len(boxes) == 1 {
							slots, _ := boxes[0]["portList"].([]map[string]any)
							if len(slots) == 4 {
								port = slots[1]
							}
						}
					} else {
						expectedSlot = "R1A"
						port, _ = attrs["rackFilament"].(map[string]any)
					}
					verified = port["cId"] == expectedSlot && port["selected"] == step.selected && port["state"] == 0 &&
						attrs["feedStateProgress"] == 100 && attrs["feedStateTemp2"] == 210
					break
				}
			}
			select {
			case <-operationCtx.Done():
			case <-ticker.C:
			}
		}
		finish()
		ticker.Stop()
		if !verified {
			t.Fatalf("filament command %d on %s did not show expected activity and selection", step.feed, step.slot)
		}
	}
	for i, step := range []struct {
		command, reply, xPrefix string
	}{
		{"G0 X42", `{"code":0}`, "X:42.00 "},
		{"G0 X351", `{"code":-1}`, "X:42.00 "},
		{"G28 X Y", `{"code":0}`, "X:0.00 Y:0.00 "},
		{"G0 X42\nM104 S300", `{"code":-1}`, "X:0.00 Y:0.00 "},
	} {
		body := fmt.Sprintf(`{"method":"set","params":{"gcodeCmd":%q}}`, step.command)
		_, reply, _ := dispatcher.dispatch(ctx, fmt.Sprintf("%s%d", requestPrefix, 120+i), false, []byte(body))
		attrs, _, err := snapshot(ctx, backend, "", *controls)
		if string(reply) != step.reply || err != nil || !strings.HasPrefix(fmt.Sprint(attrs["curPosition"]), step.xPrefix) {
			t.Fatalf("unexpected motion result for %q: %s, position=%v, err=%v", step.command, reply, attrs["curPosition"], err)
		}
	}

	for i, input := range []struct{ value, reply string }{{"1", `{"code":-1}`}, {"0", `{"code":0}`}} {
		request := []byte(`{"method":"set","params":{"autohome":` + input.value + `}}`)
		_, reply, _ := dispatcher.dispatch(ctx, fmt.Sprintf("%s%d", requestPrefix, 125+i), false, request)
		if string(reply) != input.reply {
			t.Fatalf("autohome %s returned %s", input.value, reply)
		}
	}
	homed, _, err := snapshot(ctx, backend, "", *controls)
	if err != nil || homed["curPosition"] != "X:0.00 Y:0.00 Z:0.00" {
		t.Fatalf("autohome did not reset all axes: %v, %v", homed["curPosition"], err)
	}

	for i, step := range []struct {
		params, reply string
	}{
		{`{"enableSelfTest":1}`, `{"code":0}`},
		{`{"chatteringOpt":0,"autoLeveling":1}`, `{"code":0}`},
		{`{"autoLeveling":2}`, `{"code":-1}`},
		{`{"enableSelfTest":0,"led":0}`, `{"code":-1}`},
	} {
		body := []byte(`{"method":"set","params":` + step.params + "}")
		_, reply, attrs := dispatcher.dispatch(ctx, fmt.Sprintf("%s%d", requestPrefix, 130+i), false, body)
		if string(reply) != step.reply || len(attrs) != 0 {
			t.Fatalf("unexpected preparation option result: %s, attributes=%q", reply, attrs)
		}
	}
	settings, _, err := snapshot(ctx, backend, "", *controls)
	if err != nil || settings["enableSelfTest"] != 1 || settings["autoLeveling"] != 1 || settings["chatteringOpt"] != 0 {
		t.Fatalf("unexpected preparation settings snapshot: %v", err)
	}

	start := []byte(`{"method":"set","params":{"opGcodeFile":"printbox:/local/fixture_cube.gcode","enableSelfTest":0,"printId":"fixture-job"}}`)
	_, preparedReply, preparedAttrs := dispatcher.dispatch(ctx, requestPrefix+"140", false, start)
	if string(preparedReply) != `{"code":0}` || len(preparedAttrs) != 0 {
		t.Fatalf("unexpected local start with preparation: %s, attrs=%q", preparedReply, preparedAttrs)
	}

	running, _, err := snapshot(ctx, backend, "", *controls)
	if err != nil || running["state"] != 1 || running["print"] != "fixture_cube.gcode" || running["enableSelfTest"] != 0 ||
		running["opGcodeFile"] != "printbox:/local/fixture_cube.gcode" || running["printId"] != "fixture-job" {
		t.Fatalf("prepared local print did not start: state=%v, error=%v", running["state"], err)
	}

}
