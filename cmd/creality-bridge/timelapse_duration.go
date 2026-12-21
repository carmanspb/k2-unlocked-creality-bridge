package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
)

// timelapseDuration reads the MP4 movie header without transferring the video.
// A box's size lets us skip media data even when the movie header is at the end.
func (m *moonraker) timelapseDuration(ctx context.Context, root, name string, size int64) int {
	endpoint, err := m.mediaURL(root, name)
	if err != nil {
		return 0
	}

	read := func(offset int64, dst []byte) bool {
		return m.readMediaRange(ctx, endpoint, size, offset, dst)
	}
	start, end := findMP4Box(read, 0, size, "moov")
	start, end = findMP4Box(read, start, end, "mvhd")
	if end-start < 20 {
		return 0
	}
	payload := make([]byte, min(end-start, 32))
	if !read(start, payload) {
		return 0
	}
	return movieHeaderSeconds(payload)
}

// findMP4Box returns the payload bounds of a direct child box.
func findMP4Box(read func(int64, []byte) bool, offset, end int64, name string) (int64, int64) {
	for boxes := 0; end-offset >= 8 && boxes < 32; boxes++ {
		var header [8]byte
		if !read(offset, header[:]) {
			break
		}
		length := uint64(binary.BigEndian.Uint32(header[:4]))
		headerSize := int64(len(header))
		switch length {
		case 0:
			length = uint64(end - offset)
		case 1:
			var extended [8]byte
			if end-offset < 16 || !read(offset+8, extended[:]) {
				return 0, 0
			}
			length = binary.BigEndian.Uint64(extended[:])
			headerSize += int64(len(extended))
		}
		if length < uint64(headerSize) || length > uint64(end-offset) {
			break
		}
		if string(header[4:]) == name {
			return offset + headerSize, offset + int64(length)
		}
		offset += int64(length)
	}
	return 0, 0
}

func movieHeaderSeconds(payload []byte) int {
	var timescale uint32
	var ticks uint64
	switch payload[0] {
	case 0:
		timescale = binary.BigEndian.Uint32(payload[12:16])
		duration := binary.BigEndian.Uint32(payload[16:20])
		if duration == ^uint32(0) {
			return 0
		}
		ticks = uint64(duration)
	case 1:
		if len(payload) < 32 {
			return 0
		}
		timescale = binary.BigEndian.Uint32(payload[20:24])
		ticks = binary.BigEndian.Uint64(payload[24:32])
		if ticks == ^uint64(0) {
			return 0
		}
	default:
		return 0
	}
	if timescale == 0 || ticks == 0 {
		return 0
	}
	seconds := ticks / uint64(timescale)
	if seconds > 1<<31-1 {
		return 0
	}
	return max(1, int(seconds))
}

func (m *moonraker) readMediaRange(ctx context.Context, endpoint string, size, offset int64, dst []byte) bool {
	last := offset + int64(len(dst)) - 1
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, last))
	resp, err := m.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent ||
		resp.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", offset, last, size) {
		return false
	}
	_, err = io.ReadFull(resp.Body, dst)
	return err == nil
}
