package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

type timelapseFile struct {
	gcodeFile
	PrintID          string `json:"print_id"`
	Gcode            string `json:"gcode_file"`
	GcodeName        string `json:"gcode_name"`
	MediaPath        string `json:"media_path"`
	HistoryThumbnail string `json:"history_thumbnail"`
	Start, End       string
	Duration         *float64
	cover            string
}

func (d *rpcDispatcher) timelapsePage(ctx context.Context, params map[string]json.RawMessage) []byte {
	root := d.cfg.Printer.TimelapseRoot
	page, err := strconv.ParseUint(string(params["pageNo"]), 10, 16)
	if err != nil || len(params) != 2 || page == 0 || string(params["getElapseInfor"]) != "1" {
		return controlReply(false)
	}
	var files []timelapseFile
	if d.cfg.Printer.Controls.PeripheralProfile != "stock-k2" || d.cfg.Printer.MediaBaseURL != "" {
		var valid bool
		if root == "" {
			return controlReply(false)
		}
		files, valid = d.timelapseFiles(ctx)
		if !valid {
			return controlReply(false)
		}
	}
	slices.SortFunc(files, func(a, b timelapseFile) int {
		if a.Modified > b.Modified {
			return -1
		}
		if a.Modified < b.Modified {
			return 1
		}
		return strings.Compare(a.Path, b.Path)
	})
	const size = 5
	start := min(int(page-1)*size, len(files))
	end := min(start+size, len(files))
	items := make([]map[string]any, 0, end-start)
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, clip := range files[start:end] {
		item := d.timelapseItem(ctx, wait, root, clip)
		if item == nil {
			return controlReply(false)
		}
		items = append(items, item)
	}
	body, err := json.Marshal(map[string]any{
		"cmd": "getElapseInfor", "sn": d.cfg.Printer.CloudSerial(),
		"pageNo": page, "total_pages": (len(files) + size - 1) / size, "totalPrint": len(files),
		"content": items,
	})
	if err != nil || len(body) > maxRPCBody {
		return controlReply(false)
	}
	return body
}

func (d *rpcDispatcher) timelapseFiles(ctx context.Context) ([]timelapseFile, bool) {
	root := d.cfg.Printer.TimelapseRoot
	var listed []timelapseFile
	if err := d.backend.fileQuery(ctx, "/server/files/list", url.Values{"root": {root}}, &listed); err != nil {
		return nil, false
	}
	covers := make(map[string]string)
	files := listed[:0]
	for _, entry := range listed {
		if !relativeFile(entry.Path) || entry.Size <= 0 || entry.Modified < 0 || entry.Modified >= 1<<53 ||
			!strings.Contains(entry.Permissions, "r") {
			continue
		}
		ext := path.Ext(entry.Path)
		switch strings.ToLower(ext) {
		case ".mp4":
			files = append(files, entry)
		case ".png", ".jpg", ".jpeg":
			stem := strings.TrimSuffix(entry.Path, ext)
			previous := covers[stem]
			// Keep PNG preference for clips that already have a PNG cover.
			previousPNG := strings.EqualFold(path.Ext(previous), ".png")
			currentPNG := strings.EqualFold(ext, ".png")
			if previous == "" || currentPNG && !previousPNG || currentPNG == previousPNG && entry.Path < previous {
				covers[stem] = entry.Path
			}
		}
	}
	for i := range files {
		files[i].cover = covers[strings.TrimSuffix(files[i].Path, path.Ext(files[i].Path))]
	}
	return files, true
}

func mediaRecordID(root string, clip gcodeFile) string {
	sum := sha256.Sum256([]byte(root + "\x00" + clip.Path + "\x00" +
		strconv.FormatFloat(clip.Modified, 'f', -1, 64) + "\x00" + strconv.FormatInt(clip.Size, 10)))
	return hex.EncodeToString(sum[:12])
}

func (d *rpcDispatcher) clipURL(root string, clip timelapseFile) (string, error) {
	if clip.MediaPath == clip.Path && relativeFile(clip.MediaPath) {
		return url.JoinPath(d.cfg.Printer.MediaBaseURL, (&url.URL{Path: clip.MediaPath}).EscapedPath())
	}
	return url.JoinPath(d.cfg.Printer.MediaBaseURL, root, (&url.URL{Path: clip.Path}).EscapedPath())
}

func (d *rpcDispatcher) timelapseItem(ctx, wait context.Context, root string, clip timelapseFile) map[string]any {
	target, err := d.clipURL(root, clip)
	if err != nil {
		return nil
	}
	name := path.Base(clip.Path)
	media := map[string]any{"file": target, "name": name, "size": clip.Size, "upload": 0}
	if clip.Duration != nil && *clip.Duration > 0 && *clip.Duration <= 1<<31-1 {
		media["duration"] = max(1, int(*clip.Duration))
	} else if duration := d.backend.timelapseDuration(wait, root, clip.Path, clip.Size); duration > 0 {
		media["duration"] = duration
	}
	id := mediaRecordID(root, clip.gcodeFile)
	if d.cfg.Cloud.TimelapseUpload && d.uploader != nil {
		if record := d.uploader.record(id); record != "" {
			media["upload"] = 1
			media["videoId"], media["cloudElapseVideoId"], media["cloudElapseVideold"] = record, record, record
		}
	}
	printID := id
	if safeUploadText(clip.PrintID, 1024) {
		printID = clip.PrintID
	}
	item := map[string]any{"printId": printID, "gcodeName": strings.TrimSuffix(name, path.Ext(name)),
		"elapsefiles": []map[string]any{media}}
	var thumbnail, localPreview, coverName string
	previewID := id
	if clip.cover != "" {
		thumbnail, _ = url.JoinPath(d.cfg.Printer.MediaBaseURL, root, (&url.URL{Path: clip.cover}).EscapedPath())
	}
	if relativeFile(clip.Gcode) && strings.EqualFold(path.Ext(clip.Gcode), ".gcode") {
		item["gcodeFile"] = clip.Gcode
		item["gcodeName"] = strings.TrimSuffix(path.Base(clip.Gcode), path.Ext(clip.Gcode))
		coverName = clip.Gcode
		if thumbnail == "" || d.cfg.Cloud.FilePreviews {
			if _, gcodeCover := d.preview(ctx, clip.Gcode); gcodeCover != "" {
				thumbnail = gcodeCover
				localPreview = cloudStockThumbnailPath(clip.Gcode)
				previewID = d.timelapsePreviewID(ctx, id, clip)
			}
		}
	}
	if d.uploader != nil && d.video != nil {
		var preview cloudPreview
		token := d.video.currentToken()
		if coverName != "" && thumbnail != "" && (d.cfg.Cloud.FilePreviews || d.cfg.Cloud.TimelapseUpload) {
			preview = d.uploader.previewForReply(ctx, wait, previewID, thumbnail, coverName, token)
		} else if d.cfg.Cloud.FilePreviews {
			preview = d.uploader.previewForReplyWithLoader(ctx, wait, id, clip.Path, token, func(ctx context.Context) []byte {
				return d.backend.timelapseCover(ctx, root, clip)
			})
		}
		if preview.URL != "" {
			item["printId"] = preview.ID
			thumbnail, localPreview = preview.URL, preview.URL
		}
	}
	if clip.GcodeName != "" && len(clip.GcodeName) <= 255 && !strings.ContainsAny(clip.GcodeName, "\r\n\x00") {
		item["gcodeName"] = clip.GcodeName
	}
	const layout = "2006-01-02_15-04-05"
	start, startErr := time.Parse(layout, clip.Start)
	end, endErr := time.Parse(layout, clip.End)
	if startErr == nil && endErr == nil && !end.Before(start) {
		item["start"], item["end"] = clip.Start, clip.End
	}
	if thumbnail != "" {
		item["cxy_thumbnail"], media["cxy_thumbnail"] = thumbnail, thumbnail
		if localPreview == "" {
			localPreview = thumbnail
		}
		for _, field := range []string{"thumbnail", "preview"} {
			item[field], media[field] = localPreview, localPreview
		}
	}
	if thumbnail == "" && relativeFile(clip.HistoryThumbnail) {
		if image, err := url.JoinPath(d.cfg.Printer.MediaBaseURL, (&url.URL{Path: clip.HistoryThumbnail}).EscapedPath()); err == nil {
			item["thumbnail"], item["cxy_thumbnail"] = image, image
		}
	}
	return item
}

// The reference uses the G-code's hosted print record for a timelapse that uses its cover.
func (d *rpcDispatcher) timelapsePreviewID(ctx context.Context, clipID string, clip timelapseFile) string {
	if !d.cfg.Cloud.FilePreviews || !relativeFile(clip.Gcode) {
		return clipID
	}
	files, err := d.backend.gcodeCatalog(ctx)
	if err == nil {
		for _, file := range files {
			if file.Path == clip.Gcode {
				return mediaRecordID("gcodes", file)
			}
		}
	}
	return clipID
}

func (d *rpcDispatcher) timelapseControl(ctx context.Context, raw json.RawMessage) bool {
	root := d.cfg.Printer.TimelapseRoot
	fields, valid := rpcObject(json.NewDecoder(bytes.NewReader(raw)))
	upload := string(fields["cmd"]) == `"upload"`
	if root == "" || !valid || (!upload && string(fields["cmd"]) != `"remove"`) ||
		(upload && (!d.cfg.Cloud.TimelapseUpload || d.uploader == nil || d.video == nil)) {
		return false
	}
	var id, target, token string
	if json.Unmarshal(fields["printId"], &id) != nil || json.Unmarshal(fields["file"], &target) != nil ||
		!safeUploadText(id, 1024) || target == "" {
		return false
	}
	if rawToken := fields["token"]; rawToken != nil {
		if len(fields) != 4 || json.Unmarshal(rawToken, &token) != nil || !safeUploadText(token, 8192) {
			return false
		}
	} else if len(fields) != 3 {
		return false
	}
	d.backend.timelapseMu.Lock()
	defer d.backend.timelapseMu.Unlock()
	files, valid := d.timelapseFiles(ctx)
	if !valid {
		return false
	}
	for _, clip := range files {
		localID := mediaRecordID(root, clip.gcodeFile)
		clipURL, err := d.clipURL(root, clip)
		if err != nil || target != clipURL || (!upload && !strings.Contains(clip.Permissions, "w")) {
			continue
		}
		if localID != id && clip.PrintID != id && (d.uploader == nil ||
			(!d.uploader.previewMatches(localID, id) && !d.uploader.previewMatches(d.timelapsePreviewID(ctx, localID, clip), id))) {
			continue
		}
		if upload {
			source := clipURL
			if d.cfg.Printer.MediaPort != 0 {
				source, err = url.JoinPath(d.backend.baseURL, "server/files", root, (&url.URL{Path: clip.Path}).EscapedPath())
				if err != nil {
					return false
				}
			}
			return d.uploader.submit(ctx, localID, source, path.Base(clip.Path), clip.Size, token, d.video.deviceName())
		}
		if d.uploader != nil && d.uploader.uploading(localID) {
			return false
		}
		if !d.backend.deleteFile(ctx, root, clip.Path) {
			return false
		}
		if d.uploader != nil {
			d.uploader.forget(localID)
		}
		return true
	}
	return false
}
