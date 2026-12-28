package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func TestCloudCatalogAndLocalPrint(t *testing.T) {
	starts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/server/files/list":
			if r.URL.Query().Get("root") != "gcodes" {
				t.Error("unexpected root")
			}
			fmt.Fprint(w, `{"result":[{"path":"sub/bracket + lid.gcode","size":20480,"modified":1785508800,"permissions":"rw"},{"path":"../escape.gcode","permissions":"r"}]}`)
		case "/server/files/metadata":
			if r.URL.Query().Get("filename") != "sub/bracket + lid.gcode" {
				t.Error("unexpected metadata request")
			}
			fmt.Fprint(w, `{"result":{"filename":"sub/bracket + lid.gcode","thumbnails":[{"relative_path":".thumbs/bracket + lid.png","width":128,"height":128,"size":128},{"relative_path":".thumbs/bracket + lid.jpg","width":128,"height":128,"size":129},{"relative_path":".thumbs/bracket + lid.jpeg","width":128,"height":128,"size":129},{"relative_path":".thumbs/oversized.png","width":129,"height":129,"size":2097153}]}}`)
		case "/printer/print/start":
			starts++
			var data struct{ Filename string }
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&data) != nil || data.Filename != "sub/bracket + lid.gcode" {
				t.Error("invalid Moonraker print request")
			}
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
	d := &rpcDispatcher{backend: backend, completed: make(map[string]rpcReply), cfg: registration.Config{
		Printer: registration.PrinterConfig{MediaBaseURL: "http://media.example.invalid:17128"},
	}}
	ctx := context.Background()
	_, reply, attrs := d.dispatch(ctx, requestPrefix+"1", false, []byte(`{"method":"get","params":{"reqGcodeFile":0}}`))
	var page struct {
		Code      *int
		PFileList []struct {
			Name         string
			ThumbnailURL string `json:"cxy_thumbnail"`
		}
	}
	if json.Unmarshal(reply, &page) != nil || page.Code == nil || *page.Code != 0 ||
		len(attrs) != 2 || len(page.PFileList) != 1 ||
		page.PFileList[0].Name != "bracket + lid.gcode" ||
		page.PFileList[0].ThumbnailURL != "http://media.example.invalid:17128/gcodes/sub/.thumbs/bracket%20%2B%20lid.jpg" {
		t.Fatalf("catalog reply=%s attributes=%d", reply, len(attrs))
	}
	var tkResult struct {
		Result struct {
			Files []struct {
				CreateTime  int64 `json:"create_time"`
				CustomTypes int   `json:"custom_types"`
			} `json:"pFileList"`
			Native     []json.RawMessage `json:"retGcodeFileInfo2"`
			PageSize   int               `json:"page_size"`
			TotalPages int               `json:"total_page"`
		}
	}
	if json.Unmarshal(reply, &tkResult) != nil || len(tkResult.Result.Files) != 1 ||
		len(tkResult.Result.Native) != 1 || tkResult.Result.PageSize != 1 || tkResult.Result.TotalPages != 1 ||
		tkResult.Result.Files[0].CreateTime != 1785508800 || tkResult.Result.Files[0].CustomTypes != 1 {
		t.Fatalf("missing TK structured result: %s", reply)
	}

	bridgePreview := "https://fixture.oss-cn-shanghai.aliyuncs.com/part.png"
	file := gcodeFile{Path: "sub/bracket + lid.gcode", Size: 20480, Modified: 1785508800}
	d.uploader = &timelapseUploads{previews: map[string]cloudPreview{
		mediaRecordID("gcodes", file): {ID: "fixture-job", URL: bridgePreview},
	}}
	d.video = newCloudVideo("global", "")
	d.cfg.Cloud.FilePreviews = true
	_, replay, publications := d.dispatch(ctx, requestPrefix+"1", false, []byte(`{"method":"get","params":{"reqGcodeFile":0}}`))
	if !bytes.Equal(replay, reply) || !reflect.DeepEqual(publications, attrs) {
		t.Fatal("duplicate catalog ID did not replay its original reply and publications")
	}
	_, reply, attrs = d.dispatch(ctx, requestPrefix+"99", false, []byte(`{"method":"get","params":{"reqGcodeFile":0}}`))
	if json.Unmarshal(reply, &page) != nil || len(page.PFileList) != 1 || page.PFileList[0].ThumbnailURL != bridgePreview ||
		len(attrs) != 2 || !bytes.Contains(attrs[0], []byte(bridgePreview)) || bytes.Contains(attrs[1], []byte(bridgePreview)) {
		t.Fatalf("hosted catalog reply=%s attrs=%s", reply, attrs)
	}
	for i, tc := range []struct {
		method, key, reference string
	}{
		{"set", "parseLocalGCodeFile", "printbox:/local/sub/bracket + lid.gcode"},
		{"get", "queryParseGCode", "/local/sub/bracket + lid.gcode"},
		{"get", "queryParseGCode", "printbox:/local/sub/bracket + lid.gcode"},
		{"set", "parseLocalGCodeFile", gcodeRoot + "sub/bracket + lid.gcode"},
		{"get", "queryParseGCode", gcodeRoot + "sub/bracket + lid.gcode"},
	} {
		message := fmt.Sprintf(`{"method":%q,"params":{%q:%q}}`, tc.method, tc.key, tc.reference)
		_, reply, _ = d.dispatch(ctx, fmt.Sprintf("%s%d", requestPrefix, 10+i), false, []byte(message))
		var result struct {
			Code            *int
			State, Progress int
			URL             string
		}
		if json.Unmarshal(reply, &result) != nil || result.Code == nil || *result.Code != 0 ||
			result.State != 2 || result.Progress != 100 || result.URL != tc.reference {
			t.Fatalf("metadata reply: %s", reply)
		}
	}
	for range 2 {
		_, reply, attrs = d.dispatch(ctx, requestPrefix+"2", false,
			[]byte(`{"method":"set","params":{"opGcodeFile":"printbox:/local/sub/bracket + lid.gcode"}}`))
		if string(reply) != `{"code":0}` || len(attrs) != 1 ||
			string(attrs[0]) != `{"opGcodeFile":"printbox:/local/sub/bracket + lid.gcode"}` {
			t.Fatalf("start reply=%s attrs=%s", reply, attrs)
		}
	}
	_, reply, _ = d.dispatch(ctx, requestPrefix+"3", false,
		[]byte(`{"method":"set","params":{"opGcodeFile":"printbox:/local/../escape.gcode"}}`))
	if string(reply) != `{"code":-1}` || starts != 1 {
		t.Fatalf("blocked path reply=%s starts=%d", reply, starts)
	}
	d.cfg.Printer.Controls.NativeCFS = true
	d.cfg.Printer.Controls.PeripheralProfile = "stock-k2"
	_, reply, attrs = d.dispatch(ctx, requestPrefix+"20", false,
		[]byte(`{"method":"set","params":{"opGcodeFile":"printbox:/mnt/UDISK/printer_data/gcodes/sub/bracket + lid.gcode","enableCfs":1,"enableSelfTest":0,"filamentsList":[],"printId":"fixture-job","token":"fixture-token"}}`))
	if string(reply) != `{"code":0}` || len(attrs) != 1 ||
		string(attrs[0]) != `{"opGcodeFile":"printbox:/local/sub/bracket + lid.gcode","printId":"fixture-job"}` || starts != 2 {
		t.Fatalf("app print reply=%s attrs=%s starts=%d", reply, attrs, starts)
	}
	for i, options := range []string{
		`"enableSelfTest":1`, `"filamentsList":[{"filamentId":"T1A","cId":"T1B"}]`,
		`"filamentsList":null`, `"unknown":0`,
	} {
		_, reply, _ = d.dispatch(ctx, fmt.Sprintf("%s%d", requestPrefix, 21+i), false,
			[]byte(`{"method":"set","params":{"opGcodeFile":"printbox:/local/sub/bracket + lid.gcode",`+options+`}}`))
		if string(reply) != `{"code":-1}` || starts != 2 {
			t.Fatalf("unsupported preparation reply=%s starts=%d", reply, starts)
		}
	}
	// This backend has no virtual_sdcard.calibrate field. Never silently
	// start without calibration or fall back to the stock preparation API.
	d.cfg.Printer.Controls.PeripheralProfile = "native-k2"
	for i, flag := range []string{"1", "2", "true", `"1"`} {
		body := fmt.Sprintf(`{"method":"set","params":{"opGcodeFile":"printbox:/local/sub/bracket + lid.gcode","enableSelfTest":%s}}`, flag)
		_, reply, attrs := d.dispatch(ctx, fmt.Sprintf("%s%d", requestPrefix, 501+i), false, []byte(body))
		if string(reply) != `{"code":-1}` || len(attrs) != 0 || starts != 2 {
			t.Fatalf("unsupported native calibration: %s, starts=%d", reply, starts)
		}
	}

}

func TestCloudLocalFileDeletion(t *testing.T) {
	var deleted []string
	var state atomic.Value
	state.Store("printing")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/server/files/list":
			files := []gcodeFile{{Path: "sub/first #.gcode", Permissions: "rw"}, {Path: "second.gcode", Permissions: "rw"}, {Path: "read-only.gcode", Permissions: "r"}}
			json.NewEncoder(w).Encode(map[string]any{"result": files[len(deleted):]})
		case r.Method == http.MethodGet && r.URL.Path == "/printer/objects/query":
			fmt.Fprintf(w, `{"result":{"status":{"print_stats":{"state":%q,"filename":"second.gcode"}}}}`, state.Load())
		case r.Method == http.MethodDelete:
			deleted = append(deleted, r.URL.Path)
			fmt.Fprintf(w, `{"result":{"action":"delete_file","item":{"root":"gcodes","path":%q}}}`, strings.TrimPrefix(r.URL.Path, "/server/files/gcodes/"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &rpcDispatcher{backend: backend, completed: make(map[string]rpcReply)}
	_, blocked, attrs := d.dispatch(context.Background(), requestPrefix+"20", false,
		[]byte(`{"method":"set","params":{"deleteLocalFiles":["/local/sub/first #.gcode","/local/second.gcode"]}}`))
	if string(blocked) != `{"code":-1}` || len(attrs) != 0 || len(deleted) != 0 {
		t.Fatalf("batch containing active file was not rejected before deletion: %s", blocked)
	}
	state.Store("standby")
	for i, tc := range []struct {
		params string
		reply  string
		count  int
	}{
		{`{"deleteLocalFiles":["/local/second.gcode","/local/../escape.gcode"]}`, `{"code":-1}`, 0},
		{`{"deleteLocalFiles":["/local/second.gcode","/local/read-only.gcode"]}`, `{"code":-1}`, 0},
		{`{"deleteLocalFiles":["/local/second.gcode","/local/second.gcode"]}`, `{"code":-1}`, 0},
		{`{"opGcodeFile":"deletebox:/local/sub/first #.gcode"}`, `{"code":0}`, 1},
		{`{"deleteLocalFiles":["/local/second.gcode"]}`, `{"code":0}`, 2},
	} {
		for range 2 {
			_, reply, publications := d.dispatch(context.Background(), fmt.Sprintf("%s%d", requestPrefix, i+1), false,
				[]byte(`{"method":"set","params":`+tc.params+`}`))
			var refreshed struct {
				Code  int
				Files []gcodeFile `json:"pFileList"`
			}
			valid := string(reply) == tc.reply
			if tc.count != 0 {
				valid = json.Unmarshal(reply, &refreshed) == nil && refreshed.Code == 0 && len(refreshed.Files) == 3-tc.count
				if len(publications) != 2 || !strings.Contains(string(publications[0]), "retGcodeFileInfo") ||
					!strings.Contains(string(publications[1]), "pFileList") {
					t.Fatalf("missing ordered catalog publications: %q", publications)
				}
			}
			if !valid || len(deleted) != tc.count {
				t.Fatalf("case %d returned %s with %d deletions", i, reply, len(deleted))
			}
		}
	}
	if deleted[0] != "/server/files/gcodes/sub/first #.gcode" || deleted[1] != "/server/files/gcodes/second.gcode" {
		t.Fatalf("unexpected Moonraker paths: %v", deleted)
	}
}

func TestCloudRenameLocalFile(t *testing.T) {
	moves := 0
	var printState atomic.Value
	printState.Store("standby")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/server/files/list":
			fmt.Fprint(w, `{"result":[{"path":"sub/old.gcode","permissions":"rw"},{"path":"existing.gcode","permissions":"r"}]}`)
		case "/printer/objects/query":
			fmt.Fprintf(w, `{"result":{"status":{"print_stats":{"state":%q,"filename":"sub/old.gcode"}}}}`, printState.Load())
		case "/server/files/move":
			moves++
			var payload struct{ Source, Dest string }
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&payload) != nil ||
				payload.Source != "gcodes/sub/old.gcode" || payload.Dest != "gcodes/new.gcode" {
				t.Error("unexpected Moonraker move")
			}
			source := "sub/old.gcode"
			if moves == 2 {
				source = "other.gcode"
			}
			fmt.Fprintf(w, `{"result":{"action":"move_file","item":{"root":"gcodes","path":"new.gcode"},"source_item":{"root":"gcodes","path":%q}}}`, source)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &rpcDispatcher{backend: backend, completed: make(map[string]rpcReply)}
	for i, tc := range []struct {
		enabled bool
		payload string
		want    bool
		moves   int
	}{
		{false, `{"opGcodeFile":"renamebox:/local:sub/old.gcode:new.gcode"}`, false, 0},
		{true, `{"opGcodeFile":"renamebox:/local:sub/old.gcode:existing.gcode"}`, false, 0},
		{true, `{"opGcodeFile":"renamebox:/local:sub/old.gcode:../new.gcode"}`, false, 0},
		{true, `{"opGcodeFile":"renamebox:/local:sub/old.gcode:new.gcode"}`, true, 1},
		{true, `{"reNameGcode":{"filePath":"/mnt/UDISK/printer_data/gcodes/sub/old.gcode","type":1,"reName":"new.gcode"}}`, false, 2},
	} {
		d.cfg.Cloud.FileRename = tc.enabled
		for range 2 {
			_, reply, attrs := d.dispatch(context.Background(), fmt.Sprintf("%s%d", requestPrefix, i+1), false,
				[]byte(`{"method":"set","params":`+tc.payload+`}`))
			if string(reply) != string(controlReply(tc.want)) || moves != tc.moves ||
				(tc.want && (len(attrs) != 1 || string(attrs[0]) != tc.payload)) {
				t.Fatalf("case %d response=%s moves=%d attrs=%s", i, reply, moves, attrs)
			}
		}
	}
	printState.Store("paused")
	_, reply, attrs := d.dispatch(context.Background(), requestPrefix+"20", false,
		[]byte(`{"method":"set","params":{"opGcodeFile":"renamebox:/local:sub/old.gcode:new.gcode"}}`))
	if string(reply) != `{"code":-1}` || moves != 2 || len(attrs) != 0 {
		t.Fatalf("active file rename returned %s and issued %d moves", reply, moves)
	}
}

func TestTKAppFilePageReplay(t *testing.T) {
	data, err := os.ReadFile("../../docs/creality-cloud/fixtures/tk-app-file-page.json")
	if err != nil {
		t.Fatal(err)
	}
	var script struct {
		Steps []struct {
			Side, Topic string
			Body        json.RawMessage
		}
	}
	if err := json.Unmarshal(data, &script); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/server/files/list" || r.URL.Query().Get("root") != "gcodes" {
			t.Error("unexpected app catalog request")
		}
		fmt.Fprint(w, `{"result":[{"path":"bracket.gcode","permissions":"r","size":20480,"modified":1785508800}]}`)
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &rpcDispatcher{backend: backend, completed: make(map[string]rpcReply)}
	type publication struct {
		topic string
		body  []byte
	}
	var outgoing []publication
	for _, step := range script.Steps {
		if step.Side == "cloud" {
			topic, reply, attrs := d.dispatch(context.Background(), step.Topic, false, step.Body)
			for _, body := range attrs {
				outgoing = append(outgoing, publication{attributesTopic, body})
			}
			outgoing = append(outgoing, publication{topic, reply})
			continue
		}
		if len(outgoing) == 0 {
			t.Fatalf("missing publication for %s", step.Topic)
		}
		next := outgoing[0]
		var got, expected any
		if next.topic != step.Topic || json.Unmarshal(next.body, &got) != nil ||
			json.Unmarshal(step.Body, &expected) != nil || !reflect.DeepEqual(got, expected) {
			t.Fatalf("publication %s %s, want %s %s", next.topic, next.body, step.Topic, step.Body)
		}
		outgoing = outgoing[1:]
	}
	if len(outgoing) != 0 {
		t.Fatalf("unexpected extra publications: %q", outgoing)
	}
}

func TestTKFilePagesKeepCatalogSnapshot(t *testing.T) {
	catalogs := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		catalogs++
		count := 6
		if catalogs > 1 {
			count = 1
		}
		files := make([]gcodeFile, 0, count)
		for i := range count {
			files = append(files, gcodeFile{Path: fmt.Sprintf("part%d.gcode", i), Size: 64, Modified: float64(10-i) + 0.5, Permissions: "rw"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": files})
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &rpcDispatcher{backend: backend, completed: make(map[string]rpcReply)}
	for i, tc := range []struct {
		page, calls int
		want        string
	}{
		{1, 0, `{"code":-1}`},
		{65536, 0, `{"code":-1}`},
		{0, 1, `/local:part0.gcode:64:10.5;`},
		{1, 1, `{"code":0,"retGcodeFileInfo":{"fileinfo":"/local:part5.gcode:64:5.5;","pageindex":1,"tf":0}}`},
		{0, 2, `/local:part0.gcode:64:10.5;`},
		{1, 2, `{"code":0,"retGcodeFileInfo":null}`},
	} {
		body := fmt.Sprintf(`{"method":"get","params":{"reqGcodeFile":%d}}`, tc.page)
		_, reply, _ := d.dispatch(context.Background(), fmt.Sprintf("%s%d", requestPrefix, i+1), false, []byte(body))
		if !bytes.Contains(reply, []byte(tc.want)) || catalogs != tc.calls {
			t.Fatalf("case %d reply=%s catalog reads=%d", i, reply, catalogs)
		}
	}
}

func TestAppCatalogKeepsNamesWithLegacyDelimiters(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"result":[{"path":"ordinary.gcode","permissions":"r"},{"path":"part;revision:2.gcode","permissions":"r"}]}`)
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &rpcDispatcher{backend: backend, completed: make(map[string]rpcReply), cfg: registration.Config{
		Printer: registration.PrinterConfig{MediaBaseURL: "http://media.example.invalid:17128"},
	}}
	_, reply, attributes := d.dispatch(context.Background(), requestPrefix+"1", false,
		[]byte(`{"method":"get","params":{"reqGcodeFile":0}}`))
	if len(attributes) != 2 || bytes.Contains(attributes[0], []byte("/local:part;")) ||
		!bytes.Contains(attributes[0], []byte("/local:ordinary.gcode:")) ||
		!bytes.Contains(attributes[1], []byte("part;revision:2.gcode")) ||
		!bytes.Contains(reply, []byte("part;revision:2.gcode")) {
		t.Fatalf("unexpected app catalog reply=%s attributes=%s", reply, attributes)
	}
	d.cfg.Printer.MediaBaseURL = ""
	_, reply, attributes = d.dispatch(context.Background(), requestPrefix+"2", false,
		[]byte(`{"method":"get","params":{"reqGcodeFile":0}}`))
	if string(reply) != `{"code":-1}` || len(attributes) != 0 {
		t.Fatalf("legacy-only catalog accepted an ambiguous name: %s", reply)
	}
}

func TestMoonrakerDeleteRequiresMatchingReply(t *testing.T) {
	for _, reply := range []string{
		`{"result":{"action":"delete_file","item":{"root":"gcodes","path":"other.gcode"}}}`,
		`{"result":{"action":"delete_file","item":{"root":"timelapse","path":"example.gcode"}}}`,
		`{"result":{"action":"delete_file"}}`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, reply)
		}))
		backend, err := newMoonraker(server.URL)
		if err != nil {
			server.Close()
			t.Fatal(err)
		}
		deleted := backend.deleteFile(context.Background(), "gcodes", "example.gcode")
		server.Close()
		if deleted {
			t.Fatalf("accepted unrelated deletion confirmation: %s", reply)
		}
	}
}

func TestAppFilePageUsesSessionCatalog(t *testing.T) {
	var queries atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if queries.Add(1) > 1 {
			http.Error(w, "catalog unavailable", http.StatusServiceUnavailable)
			return
		}
		files := make([]gcodeFile, 6)
		for i := range files {
			files[i] = gcodeFile{Path: fmt.Sprintf("fixture-%d.gcode", i), Permissions: "r", Modified: 1.5}
		}
		json.NewEncoder(w).Encode(map[string]any{"result": files})
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := rpcDispatcher{
		backend: backend,
		cfg:     registration.Config{Printer: registration.PrinterConfig{Controls: registration.ControlConfig{PeripheralProfile: "stock-k2"}}},
	}
	_, _, _ = d.dispatch(context.Background(), requestPrefix+"10", false, []byte(`{"method":"get","params":{"reqGcodeFile":0}}`))
	_, reply, _ := d.dispatch(context.Background(), requestPrefix+"1", false, []byte(`{"method":"get","params":{"reqGcodeFile":1}}`))
	var page struct {
		Files []struct{ Name, Path, Thumbnail string } `json:"pFileList"`
	}
	if json.Unmarshal(reply, &page) != nil || len(page.Files) != 1 || page.Files[0].Name != "fixture-5.gcode" ||
		page.Files[0].Path != "/local/fixture-5.gcode" || page.Files[0].Thumbnail != "" ||
		!bytes.Contains(reply, []byte("/local:fixture-5.gcode:0:1.5;")) || queries.Load() != 1 {
		t.Fatalf("second page did not reuse the TK session catalog: %s", reply)
	}
	_, reply, publications := d.dispatch(context.Background(), requestPrefix+"2", false, []byte(`{"method":"get","params":{"reqGcodeFile":2}}`))
	if string(reply) != `{"code":0,"retGcodeFileInfo":null}` || len(publications) != 1 ||
		string(publications[0]) != `{"retGcodeFileInfo":null}` || queries.Load() != 1 {
		t.Fatalf("unexpected end-of-catalog reply: %s; attributes=%q", reply, publications)
	}
}

func TestMobileFileListUsesAttributeAndAcknowledgment(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/server/files/list" {
			t.Errorf("unexpected catalog request: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"result":[{"path":"part.gcode","size":42,"modified":1785508800.75,"permissions":"r"}]}`)
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &rpcDispatcher{backend: backend, completed: make(map[string]rpcReply), cfg: registration.Config{
		Printer: registration.PrinterConfig{MediaBaseURL: "http://media.example.invalid:17128"},
	}}
	topic, reply, attrs := d.dispatch(t.Context(), requestPrefix+"1", false,
		[]byte(`{"method":"set","params":{"reqGcodeFile":0}}`))
	const expected = `{"retGcodeFileInfo":{"fileinfo":"/local:part.gcode:42:1785508800;","pageindex":0,"tf":0}}`
	if topic != responsePrefix+"1" || string(reply) != `{"code":0}` || len(attrs) != 1 || string(attrs[0]) != expected {
		t.Fatalf("unexpected mobile catalog reply: %s %s, attributes=%s", topic, reply, attrs)
	}
	topic, reply, attrs = d.dispatch(t.Context(), requestPrefix+"2", false,
		[]byte(`{"method":"set","params":{"reqGcodeFile":1}}`))
	const empty = `{"retGcodeFileInfo":{"fileinfo":"","pageindex":1,"tf":0}}`
	if topic != responsePrefix+"2" || string(reply) != `{"code":0}` || len(attrs) != 1 || string(attrs[0]) != empty {
		t.Fatalf("unexpected end of mobile catalog: %s %s, attributes=%s", topic, reply, attrs)
	}
}
