package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestEmbeddedTimelapseCover(t *testing.T) {
	box := func(name string, parts ...[]byte) []byte {
		payload := bytes.Join(parts, nil)
		out := make([]byte, 8, 8+len(payload))
		binary.BigEndian.PutUint32(out, uint32(8+len(payload)))
		copy(out[4:], name)
		return append(out, payload...)
	}
	artwork := []byte("\xff\xd8embedded-jpeg")
	makeMP4 := func(tag string, includeCover bool) []byte {
		samples := box("stsd", []byte{0, 0, 0, 0, 0, 0, 0, 1}, box(tag, []byte{1}))
		track := box("trak", box("mdia", box("minf", box("stbl", samples))))
		var metadata []byte
		if includeCover {
			image := box("data", []byte{0, 0, 0, 13, 0, 0, 0, 0}, artwork)
			metadata = box("udta", box("meta", make([]byte, 4), box("ilst", box("covr", image))))
		}
		return append(box("moov", track, metadata), box("mdat", make([]byte, 256<<10))...)
	}
	for _, tc := range []struct {
		name, tag string
		cover     bool
		want      []byte
	}{
		{"compatible clip", "avc1", true, artwork},
		{"older codec", "avc3", true, nil},
		{"absent artwork", "avc1", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			video := makeMP4(tc.tag, tc.cover)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/server/files/timelapse/day/clip.mp4" || r.Header.Get("Range") == "" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				http.ServeContent(w, r, "clip.mp4", time.Time{}, bytes.NewReader(video))
			}))
			defer server.Close()
			backend, err := newMoonraker(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			clip := timelapseFile{gcodeFile: gcodeFile{Path: "day/clip.mp4", Size: int64(len(video))}}
			if got := backend.timelapseCover(context.Background(), "timelapse", clip); !bytes.Equal(got, tc.want) {
				t.Fatalf("artwork = %q, want %q", got, tc.want)
			}
		})
	}
}
