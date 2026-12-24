package main

import (
	"context"
	"encoding/binary"
)

func (m *moonraker) timelapseCover(ctx context.Context, root string, clip timelapseFile) []byte {
	endpoint, err := m.mediaURL(root, clip.Path)
	if err != nil {
		return nil
	}
	read := func(offset int64, dst []byte) bool {
		return m.readMediaRange(ctx, endpoint, clip.Size, offset, dst)
	}

	// The recorder writes the cover in the movie metadata. Read only that
	// bounded box and skip the video samples.
	start, end := findMP4Box(read, 0, clip.Size, "moov")
	if size := end - start; size <= 0 || size > 4*1024*1024 {
		return nil
	}
	movie := make([]byte, end-start)
	if !read(start, movie) {
		return nil
	}
	return mp4Cover(movie)
}

func mp4Box(data []byte, name string) []byte {
	start, end := findMP4Box(func(offset int64, dst []byte) bool {
		return copy(dst, data[offset:]) == len(dst)
	}, 0, int64(len(data)), name)
	return data[start:end]
}

func mp4Cover(movie []byte) []byte {
	track := mp4Box(movie, "trak")
	stream := mp4Box(mp4Box(track, "mdia"), "minf")
	samples := mp4Box(mp4Box(stream, "stbl"), "stsd")
	// The recorder writes one avc1 video track and stores artwork separately.
	if len(samples) < 8 || len(mp4Box(samples[8:], "avc1")) == 0 {
		return nil
	}

	meta := mp4Box(mp4Box(movie, "udta"), "meta")
	if len(meta) < 4 {
		return nil
	}
	cover := mp4Box(mp4Box(meta[4:], "ilst"), "covr")
	data := mp4Box(cover, "data")
	if len(data) <= 8 || len(data)-8 > maxPreviewBytes {
		return nil
	}
	switch binary.BigEndian.Uint32(data[:4]) {
	case 13, 14: // JPEG and PNG artwork tags.
		return data[8:]
	default:
		return nil
	}
}
