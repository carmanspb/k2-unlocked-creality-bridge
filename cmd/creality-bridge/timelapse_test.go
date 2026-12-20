package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func TestTimelapseHistoryAndRemoval(t *testing.T) {
	deletes := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/server/files/list":
			if r.URL.Query().Get("root") != "timelapse" {
				t.Error("unexpected catalog root")
			}
			if deletes == 0 {
				fmt.Fprint(w, `{"result":[{"path":"day/part + lid.mp4","size":300,"modified":1785508800,"permissions":"rw","duration":3},{"path":"day/part + lid.jpg","size":25,"modified":1785508800,"permissions":"r"},{"path":"../escape.mp4","size":5,"permissions":"rw"}]}`)
			} else {
				fmt.Fprint(w, `{"result":[]}`)
			}
		case "/server/files/metadata":
			fmt.Fprint(w, `{"result":{"filename":"part.gcode","thumbnails":[{"relative_path":".thumbs/part.png","width":128,"height":128,"size":128}]}}`)
		case "/server/files/timelapse/day/part + lid.mp4":
			if r.Method != "DELETE" {
				t.Error("expected Moonraker delete")
			}
			deletes++
			fmt.Fprint(w, `{"result":{"action":"delete_file","item":{"root":"timelapse","path":"day/part + lid.mp4"}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	bridge := &rpcDispatcher{backend: backend, completed: make(map[string]rpcReply), cfg: registration.Config{
		Printer: registration.PrinterConfig{MAC: "020000000001", TimelapseRoot: "timelapse", MediaBaseURL: "http://media.example.invalid"},
	}}
	type clip struct {
		File, Thumbnail, Preview string
		CxyThumbnail             string `json:"cxy_thumbnail"`
		Duration                 int
	}
	var page struct {
		Cmd     string
		Total   int `json:"totalPrint"`
		Content []struct {
			PrintID      string
			Preview      string
			CxyThumbnail string `json:"cxy_thumbnail"`
			Elapsefiles  []clip
		}
	}
	history := []byte(`{"method":"get","params":{"getElapseInfor":1,"pageNo":1}}`)
	_, reply, _ := bridge.dispatch(context.Background(), requestPrefix+"1", false, history)
	if json.Unmarshal(reply, &page) != nil || page.Cmd != "getElapseInfor" || page.Total != 1 || len(page.Content) != 1 || len(page.Content[0].Elapsefiles) != 1 {
		t.Fatalf("unexpected history: %s", reply)
	}
	item := page.Content[0]
	media := item.Elapsefiles[0]
	if media.File != "http://media.example.invalid/timelapse/day/part%20+%20lid.mp4" ||
		media.Thumbnail != "http://media.example.invalid/timelapse/day/part%20+%20lid.jpg" || media.Duration != 3 || item.CxyThumbnail != media.Thumbnail || media.CxyThumbnail != media.Thumbnail ||
		item.Preview != media.Thumbnail || media.Preview != media.Thumbnail {
		t.Fatalf("unexpected media: %+v", media)
	}
	bridge.cfg.StateDir = t.TempDir()
	bridge.uploader = newTimelapseUploads(bridge.cfg, "fixture-registration-token", backend.client, nil)
	bridge.uploader.records[item.PrintID] = "fixture-upload"
	active := make(chan struct{})
	bridge.uploader.done, bridge.uploader.activeClip = active, item.PrintID
	remove := fmt.Sprintf(`{"method":"set","params":{"ctrlVideoFiles":{"cmd":"remove","printId":%q,"file":%q}}}`, item.PrintID, media.File)
	_, response, _ := bridge.dispatch(context.Background(), requestPrefix+"10", false, []byte(remove))
	if string(response) != string(controlReply(false)) || deletes != 0 {
		t.Fatalf("remove during upload: %s; deletes=%d", response, deletes)
	}
	close(active)
	for i, target := range []string{"http://other.example.invalid/clip.mp4", media.File, media.File} {
		id := 2 + i
		if i == 2 {
			id = 3
		}
		request := fmt.Sprintf(`{"method":"set","params":{"ctrlVideoFiles":{"cmd":"remove","printId":%q,"file":%q,"token":"fixture-token"}}}`, item.PrintID, target)
		_, response, _ := bridge.dispatch(context.Background(), fmt.Sprintf("%s%d", requestPrefix, id), false, []byte(request))
		if string(response) != string(controlReply(i != 0)) {
			t.Fatalf("remove %d reply: %s", i, response)
		}
	}
	_, reply, _ = bridge.dispatch(context.Background(), requestPrefix+"4", false, history)
	if json.Unmarshal(reply, &page) != nil || page.Total != 0 || len(page.Content) != 0 || deletes != 1 || bridge.uploader.record(item.PrintID) != "" {
		t.Fatalf("unexpected empty history: %s; deletes=%d", reply, deletes)
	}
}

func TestTimelapseHistoryPagination(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/server/files/list" || r.URL.Query().Get("root") != "timelapse" {
			t.Error("unexpected Moonraker query")
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"result":[
			{"path":"old.mp4","size":1,"modified":1,"permissions":"r"},
			{"path":"e.mp4","size":1,"modified":2,"permissions":"r"},
			{"path":"c.mp4","size":1,"modified":2,"permissions":"r"},
			{"path":"a.mp4","size":1,"modified":2,"permissions":"r"},
			{"path":"d.mp4","size":1,"modified":2,"permissions":"r"},
			{"path":"b.mp4","size":1,"modified":2,"permissions":"r"},
			{"path":"ignored.mp4","size":1,"modified":3,"permissions":"w"},
			{"path":"a.png","size":1,"modified":3,"permissions":"r"}
		]}`)
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	bridge := &rpcDispatcher{backend: backend, cfg: registration.Config{Printer: registration.PrinterConfig{
		TimelapseRoot: "timelapse", MediaBaseURL: "https://media.example.invalid",
	}}}
	expected := [][]string{{"a", "b", "c", "d", "e"}, {"old"}, {}}
	for index, names := range expected {
		page := index + 1
		reply := bridge.timelapsePage(context.Background(), map[string]json.RawMessage{
			"getElapseInfor": json.RawMessage("1"),
			"pageNo":         json.RawMessage(fmt.Sprint(page)),
		})
		var history struct {
			PageNo     int
			TotalPages int `json:"total_pages"`
			TotalPrint int
			Content    []struct{ GcodeName string }
		}
		if json.Unmarshal(reply, &history) != nil || history.PageNo != page || history.TotalPages != 2 ||
			history.TotalPrint != 6 || history.Content == nil || len(history.Content) != len(names) {
			t.Fatalf("unexpected page %d: %s", page, reply)
		}
		for i, name := range names {
			if history.Content[i].GcodeName != name {
				t.Fatalf("page %d item %d = %q, want %q", page, i, history.Content[i].GcodeName, name)
			}
		}
	}
}

func TestTimelapseControlRejectsMissingReferenceBeforeBackendLookup(t *testing.T) {
	bridge := &rpcDispatcher{cfg: registration.Config{Printer: registration.PrinterConfig{TimelapseRoot: "timelapse"}}}
	for _, body := range []json.RawMessage{
		json.RawMessage(`{"cmd":"remove","printId":null,"file":"https://media.example.invalid/clip.mp4"}`),
		json.RawMessage(`{"cmd":"remove","printId":"fixture-job","file":""}`),
	} {
		if bridge.timelapseControl(context.Background(), body) {
			t.Fatal("accepted a removal without a complete clip reference")
		}
	}
}

func TestTimelapseRemovalSelectsClipByURLForSharedCloudPrintID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/server/files/list" && r.URL.Query().Get("root") == "gcodes":
			fmt.Fprint(w, `{"result":[{"path":"part.gcode","size":512,"modified":3,"permissions":"r"}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/server/files/list":
			fmt.Fprint(w, `{"result":[{"path":"first.mp4","size":100,"modified":1,"permissions":"rw","gcode_file":"part.gcode"},{"path":"second.mp4","size":100,"modified":2,"permissions":"rw","gcode_file":"part.gcode"}]}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/server/files/timelapse/second.mp4":
			fmt.Fprint(w, `{"result":{"action":"delete_file","item":{"root":"timelapse","path":"second.mp4"}}}`)
		default:
			t.Errorf("unexpected Moonraker request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	cfg := registration.Config{StateDir: t.TempDir(), Printer: registration.PrinterConfig{
		TimelapseRoot: "timelapse", MediaBaseURL: "https://media.example.invalid",
	}}
	cfg.Cloud.FilePreviews = true
	uploader := newTimelapseUploads(cfg, "fixture-registration-token", backend.client, nil)
	id := mediaRecordID("gcodes", gcodeFile{Path: "part.gcode", Size: 512, Modified: 3})
	uploader.previews[id] = cloudPreview{ID: "fixture-shared-job"}

	d := rpcDispatcher{cfg: cfg, backend: backend, uploader: uploader}
	if !d.timelapseControl(context.Background(), json.RawMessage(`{"cmd":"remove","printId":"fixture-shared-job","file":"https://media.example.invalid/timelapse/second.mp4"}`)) {
		t.Fatal("second clip could not be selected by its URL")
	}
}

func TestTimelapseRetainsHistoryCoverWithoutSourceGcode(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &rpcDispatcher{backend: backend, cfg: registration.Config{
		Printer: registration.PrinterConfig{MediaBaseURL: "http://media.example.invalid"},
	}}
	ctx := context.Background()
	item := d.timelapseItem(ctx, ctx, "timelapse", timelapseFile{
		gcodeFile:        gcodeFile{Path: "fixture_timelapse.mp4"},
		Gcode:            "fixture_cube.gcode",
		MediaPath:        "fixture_timelapse.mp4",
		HistoryThumbnail: "gcodes/.thumbs/fixture_cube-128x128.png",
	})
	const cover = "http://media.example.invalid/gcodes/.thumbs/fixture_cube-128x128.png"
	clip := item["elapsefiles"].([]map[string]any)[0]
	if item["thumbnail"] != cover || item["cxy_thumbnail"] != cover || clip["thumbnail"] != nil ||
		clip["file"] != "http://media.example.invalid/fixture_timelapse.mp4" {
		t.Fatalf("unexpected history after source deletion: %v", item)
	}
}

func TestPCTimelapseHistoryWithoutMedia(t *testing.T) {
	d := &rpcDispatcher{cfg: registration.Config{Printer: registration.PrinterConfig{
		MAC: "020000000001", Controls: registration.ControlConfig{PeripheralProfile: "stock-k2"},
	}}}
	for index, page := range []int{1, 65535} {
		body := fmt.Sprintf(`{"method":"get","params":{"getElapseInfor":1,"pageNo":%d}}`, page)
		_, reply, attributes := d.dispatch(context.Background(), fmt.Sprintf("%s%d", requestPrefix, index+1), false, []byte(body))
		expected := fmt.Sprintf(`{"cmd":"getElapseInfor","content":[],"pageNo":%d,"sn":"K2U-020000000001","totalPrint":0,"total_pages":0}`, page)
		if string(reply) != expected || len(attributes) != 0 {
			t.Fatalf("page %d returned %s, attributes=%s", page, reply, attributes)
		}
	}
}

func TestTKAppTimelapseHistoryReplay(t *testing.T) {
	data, err := os.ReadFile("../../docs/creality-cloud/fixtures/tk-app-timelapse-history.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Steps []struct {
			Topic string
			Body  json.RawMessage
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/server/files/list":
			fmt.Fprint(w, `{"result":[{"path":"fixture_timelapse.mp4","size":128,"modified":1785508800,"permissions":"rw",
				"media_path":"fixture_timelapse.mp4","print_id":"0123456789abcdef01234567","gcode_file":"fixture_cube.gcode",
				"gcode_name":"Fixture cube","start":"2026-11-28_12-00-00","end":"2026-11-28_12-02-00","duration":3}]}`)
		case "/server/files/metadata":
			fmt.Fprint(w, `{"result":{"filename":"fixture_cube.gcode","thumbnails":[{"relative_path":".thumbs/fixture_cube-128x128.png","width":128,"height":128,"size":128}]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	backend, err := newMoonraker(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &rpcDispatcher{backend: backend, cfg: registration.Config{Printer: registration.PrinterConfig{
		MAC: "020000000001", TimelapseRoot: "timelapse", MediaBaseURL: "http://media.example.invalid",
	}}}
	for i := 0; i < len(fixture.Steps); i += 2 {
		request, response := fixture.Steps[i], fixture.Steps[i+1]
		topic, reply, attributes := d.dispatch(context.Background(), request.Topic, false, request.Body)
		var actual, expected any
		if topic != response.Topic || len(attributes) != 0 || json.Unmarshal(reply, &actual) != nil ||
			json.Unmarshal(response.Body, &expected) != nil || !reflect.DeepEqual(actual, expected) {
			t.Fatalf("timelapse replay %d returned %s %s, want %s %s", i/2, topic, reply, response.Topic, response.Body)
		}
	}
}

func TestTimelapseDurationAndMP4Download(t *testing.T) {
	const name = "test clip.mp4"
	// Place the movie header after media data to exercise skipping a large box.
	video := make([]byte, 4096+36)
	binary.BigEndian.PutUint32(video[:4], 4096)
	copy(video[4:], "mdat")
	binary.BigEndian.PutUint32(video[4096:], 36)
	copy(video[4100:], "moov")
	binary.BigEndian.PutUint32(video[4104:], 28)
	copy(video[4108:], "mvhd")
	binary.BigEndian.PutUint32(video[4124:], 1000)
	binary.BigEndian.PutUint32(video[4128:], 3000)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/server/files/list":
			fmt.Fprintf(w, `{"result":[{"path":%q,"size":%d,"permissions":"r"}]}`, name, len(video))
		case "/server/files/timelapse/" + name:
			if r.Header.Get("Range") == "bytes=0-7,4096-4103" {
				parts := multipart.NewWriter(w)
				w.Header().Set("Content-Type", "multipart/byteranges; boundary="+parts.Boundary())
				w.WriteHeader(http.StatusPartialContent)
				for _, offset := range []int{0, 4096} {
					part, err := parts.CreatePart(textproto.MIMEHeader{
						"Content-Range": {fmt.Sprintf("bytes %d-%d/%d", offset, offset+7, len(video))},
						"Content-Type":  {"application/octet-stream"},
					})
					if err != nil {
						t.Error(err)
						return
					}
					if _, err := part.Write(video[offset : offset+8]); err != nil {
						t.Error(err)
						return
					}
				}
				if err := parts.Close(); err != nil {
					t.Error(err)
				}
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(video))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	backend, err := newMoonraker(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(backend.serveMedia("timelapse"))
	defer server.Close()
	bridge := &rpcDispatcher{backend: backend, cfg: registration.Config{
		Printer: registration.PrinterConfig{TimelapseRoot: "timelapse", MediaBaseURL: server.URL},
	}}
	reply := bridge.timelapsePage(context.Background(), map[string]json.RawMessage{
		"getElapseInfor": json.RawMessage("1"), "pageNo": json.RawMessage("1"),
	})
	var page struct {
		Content []struct {
			Elapsefiles []struct {
				File     string
				Duration int
			}
		}
	}
	if err := json.Unmarshal(reply, &page); err != nil || len(page.Content) != 1 || len(page.Content[0].Elapsefiles) != 1 {
		t.Fatalf("unexpected history: %s", reply)
	}
	clip := page.Content[0].Elapsefiles[0]
	if clip.Duration != 3 {
		t.Fatalf("duration = %d, want 3", clip.Duration)
	}
	for _, tc := range []struct {
		method, byteRange string
		status            int
		body              []byte
	}{
		{http.MethodHead, "", http.StatusOK, nil},
		{http.MethodGet, "", http.StatusOK, video},
		{http.MethodGet, "bytes=4096-4103", http.StatusPartialContent, video[4096:4104]},
	} {
		req, err := http.NewRequest(tc.method, clip.File, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Range", tc.byteRange)
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != tc.status || !bytes.Equal(body, tc.body) {
			t.Fatalf("%s %q returned status %d and %d bytes: %v", tc.method, tc.byteRange, resp.StatusCode, len(body), err)
		}
		disposition, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
		if err != nil || disposition != "inline" || params["filename"] != name || resp.Header.Get("Content-Type") != "video/mp4" {
			t.Fatalf("unexpected media headers: %v", resp.Header)
		}
	}

	req, err := http.NewRequest(http.MethodGet, clip.File, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=0-7,4096-4103")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	contentType, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || resp.StatusCode != http.StatusPartialContent || contentType != "multipart/byteranges" {
		t.Fatalf("unexpected multipart response: %s %v", resp.Status, resp.Header)
	}
	parts := multipart.NewReader(resp.Body, params["boundary"])
	for _, want := range [][]byte{video[:8], video[4096:4104]} {
		part, err := parts.NextPart()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(part)
		if err != nil || !bytes.Equal(body, want) {
			t.Fatalf("unexpected multipart range: %x, %v", body, err)
		}
	}
}
