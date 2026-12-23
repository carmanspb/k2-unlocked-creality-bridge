package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const gcodeRoot = "/mnt/UDISK/printer_data/gcodes/"

type gcodeFile struct {
	Path        string
	Size        int64
	Modified    float64
	Permissions string
}

type gcodeMetadata struct {
	Filename   string
	Size       int64
	Modified   float64
	Thumbnails []struct {
		RelativePath string `json:"relative_path"`
		Width        int
		Height       int
		Size         int
	}
}

func (m *moonraker) fileQuery(ctx context.Context, endpoint string, query url.Values, result any) error {
	return m.fileRequest(ctx, http.MethodGet, endpoint, query, result)
}

func (m *moonraker) fileRequest(ctx context.Context, method, endpoint string, query url.Values, result any) error {
	req, err := http.NewRequestWithContext(ctx, method, m.baseURL+endpoint+"?"+query.Encode(), nil)
	if err != nil {
		return err
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return errors.New("Moonraker files response unavailable")
	}
	defer resp.Body.Close()
	const limit = 2 * 1024 * 1024
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	envelope := struct{ Result json.RawMessage }{}
	if err != nil || resp.StatusCode != http.StatusOK || len(data) > limit ||
		json.Unmarshal(data, &envelope) != nil || len(envelope.Result) == 0 ||
		string(envelope.Result) == "null" || json.Unmarshal(envelope.Result, result) != nil {
		return errors.New("invalid Moonraker files response")
	}
	return nil
}

func (m *moonraker) deleteFile(ctx context.Context, root, name string) bool {
	endpoint, err := url.JoinPath(m.baseURL, "server/files", root, (&url.URL{Path: name}).EscapedPath())
	if err != nil {
		return false
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return false
	}
	response, err := m.client.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	const limit = 16 * 1024
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	var reply struct {
		Result struct {
			Action string
			Item   struct{ Root, Path string }
		}
	}
	return err == nil && len(data) <= limit && response.StatusCode == http.StatusOK &&
		json.Unmarshal(data, &reply) == nil && reply.Result.Action == "delete_file" &&
		reply.Result.Item.Root == root && reply.Result.Item.Path == name
}

func (d *rpcDispatcher) deleteGcodes(ctx context.Context, targets []json.RawMessage, prefix string) bool {
	if len(targets) == 0 || len(targets) > 32 {
		return false
	}
	names := make([]string, 0, len(targets))
	seen := make(map[string]bool, len(targets))
	for _, target := range targets {
		name, ok := localFile(target, prefix)
		if !ok || seen[name] {
			return false
		}
		names = append(names, name)
		seen[name] = true
	}
	if !d.backend.canDeleteGcodes(ctx, names) {
		return false
	}
	for _, name := range names {
		if ctx.Err() != nil {
			return false
		}
		d.catalogVersion.Add(1)
		if !d.backend.deleteFile(ctx, "gcodes", name) {
			return false
		}
	}
	return true
}

func (m *moonraker) canDeleteGcodes(ctx context.Context, names []string) bool {
	files, err := m.gcodeCatalog(ctx)
	if err != nil {
		return false
	}
	for _, name := range names {
		if !slices.ContainsFunc(files, func(file gcodeFile) bool {
			return file.Path == name && strings.Contains(file.Permissions, "w")
		}) {
			return false
		}
	}
	return m.canMutateGcodes(ctx, names)
}

func (m *moonraker) canMutateGcodes(ctx context.Context, names []string) bool {
	var status struct {
		PrintStats struct {
			State    string
			Filename *string
		} `json:"print_stats"`
	}
	if m.query(ctx, url.Values{"print_stats": {"state,filename,print_duration,info"}}, &status) != nil {
		return false
	}
	job := status.PrintStats
	if _, valid := jobStates[job.State]; !valid || job.Filename == nil ||
		(*job.Filename != "" && !relativeFile(*job.Filename)) {
		return false
	}
	return (job.State != "printing" && job.State != "paused") ||
		(*job.Filename != "" && !slices.Contains(names, *job.Filename))
}

func relativeFile(name string) bool {
	return name != "" && len(name) <= 1024 && name != "." &&
		!path.IsAbs(name) && path.Clean(name) == name && name != ".." && !strings.HasPrefix(name, "../") &&
		!strings.ContainsRune(name, '\\') && strings.IndexFunc(name, unicode.IsControl) < 0
}

func localFile(raw json.RawMessage, prefix string) (string, bool) {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	value, ok := strings.CutPrefix(value, prefix)
	if !ok {
		return "", false
	}
	for _, root := range []string{"/local/", gcodeRoot} {
		if name, ok := strings.CutPrefix(value, root); ok && relativeFile(name) {
			return name, true
		}
	}
	return "", false
}

func (m *moonraker) gcodeCatalog(ctx context.Context) ([]gcodeFile, error) {
	var files []gcodeFile
	if err := m.fileQuery(ctx, "/server/files/list", url.Values{"root": {"gcodes"}}, &files); err != nil {
		return nil, err
	}
	valid := files[:0]
	for _, file := range files {
		if relativeFile(file.Path) && file.Size >= 0 && file.Modified >= 0 && file.Modified < 1<<53 &&
			strings.Contains(file.Permissions, "r") {
			valid = append(valid, file)
		}
	}
	return valid, nil
}

func (m *moonraker) hasGcode(ctx context.Context, name string) bool {
	files, err := m.gcodeCatalog(ctx)
	return err == nil && slices.ContainsFunc(files, func(file gcodeFile) bool { return file.Path == name })
}

func (m *moonraker) gcodeMetadata(ctx context.Context, name string) (gcodeMetadata, error) {
	var metadata gcodeMetadata
	err := m.fileQuery(ctx, "/server/files/metadata", url.Values{"filename": {name}}, &metadata)
	if err == nil && metadata.Filename != name {
		err = errors.New("Moonraker returned metadata for a different file")
	}
	return metadata, err
}

const preparationOptionsEndpoint = "/printer/print/preparation_options"

func (m *moonraker) readPreparationOptions(ctx context.Context) (map[string]json.RawMessage, error) {
	var options map[string]json.RawMessage
	err := m.fileQuery(ctx, preparationOptionsEndpoint, nil, &options)
	return options, err
}

func (d *rpcDispatcher) preparationOptions(ctx context.Context, params map[string]json.RawMessage) ([]byte, [][]byte, bool) {
	if params["enableSelfTest"] == nil && params["autoLeveling"] == nil && params["chatteringOpt"] == nil {
		return nil, nil, false
	}
	if d.cfg.Printer.Controls.PeripheralProfile != "stock-k2" ||
		(len(params) != 1 && (len(params) != 2 || params["autoLeveling"] == nil || params["chatteringOpt"] == nil)) {
		return controlReply(false), nil, true
	}
	for key, value := range params {
		switch key {
		case "enableSelfTest", "autoLeveling", "chatteringOpt":
			if string(value) == "0" || string(value) == "1" {
				continue
			}
		}
		return controlReply(false), nil, true
	}
	body, err := json.Marshal(params)
	if err != nil || d.backend.post(ctx, preparationOptionsEndpoint, string(body)) != nil {
		return controlReply(false), nil, true
	}
	return controlReply(true), nil, true
}

func printOptions(params map[string]json.RawMessage, source string, nativeCFS, allowSelfTest bool) (string, []printAssignment, bool) {
	var id string
	assignments, ok := decodePrintAssignments(params["filamentsList"])
	if !ok || (len(assignments) > 0 && (!nativeCFS || string(params["enableCfs"]) != "1")) {
		return "", nil, false
	}
	for key, raw := range params {
		switch key {
		case source:
		case "printId", "gcodeName", "token":
			if (key == "gcodeName" && source != "print") || (key == "token" && source != "opGcodeFile") {
				return "", nil, false
			}
			limit := 255
			if key == "token" {
				limit = 8192
			}
			var value *string
			if json.Unmarshal(raw, &value) != nil || value == nil || (*value == "" && source != "print") || len(*value) > limit ||
				strings.IndexFunc(*value, unicode.IsControl) >= 0 {
				return "", nil, false
			}
			if key == "printId" {
				id = *value
			}
		case "enableSelfTest":
			if string(raw) != "0" && !(source == "print" && string(raw) == "-1") && !(allowSelfTest && string(raw) == "1") {
				return "", nil, false
			}
		case "enableCfs":
			if string(raw) != "0" && !(string(raw) == "1" && nativeCFS) {
				return "", nil, false
			}
		case "filamentsList":
		default:
			return "", nil, false
		}
	}
	return id, assignments, true
}

func (d *rpcDispatcher) fileRPC(ctx context.Context, method string, params map[string]json.RawMessage) ([]byte, [][]byte, bool) {
	if method == "set" && (params["print"] != nil || params["sendFile"] != nil) {
		reply, attributes := d.downloadRPC(ctx, params)
		return reply, attributes, true
	}
	if raw := params["opGcodeFile"]; raw != nil && method == "set" {
		var operation string
		if json.Unmarshal(raw, &operation) == nil {
			if spec, ok := strings.CutPrefix(operation, "renamebox:/local:"); ok {
				source, dest, valid := strings.Cut(spec, ":")
				if !valid || len(params) != 1 || !d.renameFile(ctx, source, dest) {
					return controlReply(false), nil, true
				}
				attrs, _ := json.Marshal(map[string]string{"opGcodeFile": operation})
				return controlReply(true), [][]byte{attrs}, true
			}
		}
		if _, ok := localFile(raw, "deletebox:"); ok {
			if len(params) != 1 || !d.deleteGcodes(ctx, []json.RawMessage{raw}, "deletebox:") {
				return controlReply(false), nil, true
			}
			reply, attrs := (&rpcDispatcher{cfg: d.cfg, backend: d.backend, video: d.video, uploader: d.uploader}).filePage(ctx, 0, filePageRich)
			return reply, attrs, true
		}
		name, ok := localFile(raw, "printbox:")
		id, assignments, optionsOK := printOptions(params, "opGcodeFile", d.cfg.Printer.Controls.NativeCFS, d.cfg.Printer.Controls.PeripheralProfile == "stock-k2")
		if !ok || !optionsOK {
			return controlReply(false), nil, true
		}
		if !d.backend.hasGcode(ctx, name) {
			return controlReply(false), nil, true
		}
		var reference string
		_ = json.Unmarshal(raw, &reference)
		appStart := d.cfg.Printer.Controls.PeripheralProfile == "stock-k2" &&
			(len(params) > 1 || strings.HasPrefix(reference, "printbox:"+gcodeRoot))
		if appStart {
			_, err := d.backend.readPreparationOptions(ctx)
			appStart = err == nil
		}
		if appStart {
			options := make(map[string]json.RawMessage)
			for _, key := range []string{"enableSelfTest", "printId"} {
				if value := params[key]; value != nil {
					options[key] = value
				}
			}
			if len(options) != 0 {
				body, err := json.Marshal(options)
				if err != nil || d.backend.post(ctx, preparationOptionsEndpoint, string(body)) != nil {
					return controlReply(false), nil, true
				}
			}
		} else if d.cfg.Printer.Controls.PeripheralProfile == "stock-k2" && string(params["enableSelfTest"]) == "1" {
			reply, _, _ := d.preparationOptions(ctx, map[string]json.RawMessage{"enableSelfTest": params["enableSelfTest"]})
			if string(reply) != string(controlReply(true)) {
				return controlReply(false), nil, true
			}
		}
		if d.backend.startPrint(ctx, name, assignments) != nil {
			return controlReply(false), nil, true
		}
		if appStart {
			return controlReply(true), nil, true
		}
		fields := map[string]string{"opGcodeFile": "printbox:/local/" + name}
		if id != "" {
			fields["printId"] = id
		}
		attrs, _ := json.Marshal(fields)
		return controlReply(true), [][]byte{attrs}, true
	}
	if len(params) != 1 {
		return nil, nil, false
	}
	if raw, exists := params["pFileList"]; exists && method == "get" {
		page, err := strconv.ParseUint(string(raw), 10, 16)
		if err != nil || page == 0 {
			return controlReply(false), nil, true
		}
		reply, attributes := d.filePage(ctx, int(page)-1, filePageStock)
		return reply, attributes, true
	}
	if raw, exists := params["reqGcodeFile"]; exists {
		page, err := strconv.ParseUint(string(raw), 10, 16)
		if err != nil {
			return controlReply(false), nil, true
		}
		format := filePageLegacy
		switch {
		case method == "set":
			format = filePageLegacySet
		case d.cfg.Printer.MediaBaseURL != "" || d.cfg.Printer.Controls.PeripheralProfile == "stock-k2":
			format = filePageRich
		}
		reply, attributes := d.filePage(ctx, int(page), format)
		return reply, attributes, true
	}
	key := "queryParseGCode"
	if method == "set" {
		key = "parseLocalGCodeFile"
	}
	if raw, exists := params[key]; exists {
		name, ok := localFile(raw, "")
		if !ok {
			name, ok = localFile(raw, "printbox:")
		}
		if !ok {
			return controlReply(false), nil, true
		}
		if !d.backend.hasGcode(ctx, name) {
			return controlReply(false), nil, true
		}
		var reference string
		_ = json.Unmarshal(raw, &reference) // localFile already validated the string.
		details := map[string]any{"state": 2, "url": reference, "progress": 100}
		if d.cfg.Printer.Controls.NativeCFS {
			if box, err := d.backend.inspectPrint(ctx, name); err == nil && len(box.Info.Tools) > 0 {
				tools := make([]map[string]string, 0, len(box.Info.Tools))
				usage := make([]float64, 0, len(box.Info.Tools))
				for _, tool := range box.Info.Tools {
					entry := map[string]string{"filamentId": strconv.Itoa(*tool.Tool + 1), "cId": printSourceID(*tool.Tool)}
					if printColor.MatchString(tool.Color) {
						entry["filamentsColor"] = "#FF" + strings.ToUpper(tool.Color[len(tool.Color)-6:])
					}
					if printMaterial.MatchString(tool.Material) && tool.Material == strings.TrimSpace(tool.Material) {
						entry["filamentType"] = tool.Material
					}
					tools = append(tools, entry)
					if tool.UsedMM != nil && *tool.UsedMM > 0 && *tool.UsedMM <= 1e9 {
						usage = append(usage, *tool.UsedMM)
					}
				}
				details["filamentsList"] = tools
				if len(usage) == len(tools) {
					details["filamentColorUsedList"] = usage
				}
			}
		}
		return rpcDataReply(details), nil, true
	}
	if raw, exists := params["reNameGcode"]; exists && method == "set" {
		fields, ok := rpcObject(json.NewDecoder(bytes.NewReader(raw)))
		source, valid := localFile(fields["filePath"], "")
		var dest string
		ok = ok && valid && len(fields) == 3 && string(fields["type"]) == "1" &&
			json.Unmarshal(fields["reName"], &dest) == nil && d.renameFile(ctx, source, dest)
		return controlReply(ok), nil, true
	}
	if raw, exists := params["deleteLocalFiles"]; exists && method == "set" {
		var targets []json.RawMessage
		if len(params) != 1 || json.Unmarshal(raw, &targets) != nil || !d.deleteGcodes(ctx, targets, "") {
			return controlReply(false), nil, true
		}
		reply, attrs := (&rpcDispatcher{cfg: d.cfg, backend: d.backend, video: d.video, uploader: d.uploader}).filePage(ctx, 0, filePageRich)
		return reply, attrs, true
	}

	return nil, nil, false
}

type filePageFormat uint8

const (
	filePageLegacy filePageFormat = iota
	filePageLegacySet
	filePageRich
	filePageStock
)

func (d *rpcDispatcher) filePage(ctx context.Context, page int, format filePageFormat) ([]byte, [][]byte) {
	app, stock := format == filePageRich, format == filePageStock
	pageSize := 5
	if stock {
		pageSize = 10
	}
	tk := !app && !stock
	files := d.tkCatalog
	if !stock && page > 0 && files == nil {
		return controlReply(false), nil
	}
	if stock || page == 0 {
		if !stock {
			d.tkCatalog = nil
		}
		var err error
		files, err = d.backend.gcodeCatalog(ctx)
		if err != nil {
			return controlReply(false), nil
		}
		slices.SortFunc(files, func(a, b gcodeFile) int {
			if a.Modified > b.Modified {
				return -1
			}
			if a.Modified < b.Modified {
				return 1
			}
			return strings.Compare(a.Path, b.Path)
		})
		if !stock {
			if tk && !legacyCatalogPaths(files) {
				return controlReply(false), nil
			}
			d.tkCatalog = files
			if d.tkCatalog == nil {
				d.tkCatalog = []gcodeFile{}
			}
		}
	} else if tk && !legacyCatalogPaths(files) {
		return controlReply(false), nil
	}
	start := min(page, len(files)/pageSize+1) * pageSize
	start = min(start, len(files))
	end := min(start+pageSize, len(files))
	previewWait, cancelPreviewWait := context.WithTimeout(ctx, 5*time.Second)
	defer cancelPreviewWait()
	var oldRecords, appRecords strings.Builder
	rows := make([]map[string]any, 0, end-start)
	native := make([]map[string]any, 0, end-start)
	for _, file := range files[start:end] {
		legacyPath := !strings.ContainsAny(file.Path, ":;")
		timestamp := int64(file.Modified)
		modified := strconv.FormatInt(timestamp, 10)
		if !stock && format != filePageLegacySet {
			modified = strconv.FormatFloat(file.Modified, 'f', -1, 64)
		}
		if !stock && legacyPath {
			fmt.Fprintf(&oldRecords, "/local:%s:%d:%s;", file.Path, file.Size, modified)
		}
		root := gcodeRoot
		if d.cfg.Printer.MediaBaseURL == "" {
			root = "/local/"
		}
		row := map[string]any{"name": file.Path, "path": root + file.Path,
			"file_size": file.Size, "file_create_time": timestamp, "thumbnail": ""}
		if (app || stock) && d.cfg.Printer.MediaBaseURL != "" {
			row["name"], row["preview"] = path.Base(file.Path), ""
		}
		if app {
			row["create_time"], row["custom_types"] = timestamp, 1
		}
		if app || stock {
			if _, image := d.preview(ctx, file.Path); image != "" {
				stockPath := cloudStockThumbnailPath(file.Path)
				reference := "humbnail/" + stockPath
				if app && legacyPath && !strings.ContainsAny(reference, ":;") {
					fmt.Fprintf(&appRecords, "/local:%s:%d::%d::%s;", file.Path, file.Size, timestamp, reference)
				}
				if d.cfg.Cloud.FilePreviews && d.uploader != nil && d.video != nil {
					id := mediaRecordID("gcodes", file)
					if preview := d.uploader.previewForReply(ctx, previewWait, id, image, file.Path, d.video.currentToken()); preview.URL != "" {
						image = preview.URL
					}
				}
				row["cxy_thumbnail"] = image
				row["thumbnail"] = stockPath
				row["preview"] = row["thumbnail"]
				native = append(native, map[string]any{"name": row["name"], "path": gcodeRoot + file.Path,
					"file_size": file.Size, "file_create_time": timestamp, "thumbnail": reference, "preview": row["preview"], "cxy_thumbnail": image,
					"create_time": timestamp, "custom_types": 1})
			} else {
				native = append(native, row)
			}
		}
		rows = append(rows, row)
	}
	if stock {
		catalog := map[string]any{"pFileList": rows, "page_size": len(rows), "total_page": (len(files) + pageSize - 1) / pageSize}
		attributes, err := json.Marshal(catalog)
		if err != nil || len(attributes) > maxRPCBody {
			return controlReply(false), nil
		}
		catalog["code"] = 0
		reply, err := json.Marshal(catalog)
		if err != nil || len(reply) > maxRPCBody {
			return controlReply(false), nil
		}
		return reply, [][]byte{attributes}
	}
	var record any
	if page == 0 || len(rows) > 0 || format == filePageLegacySet {
		record = map[string]any{"tf": 0, "fileinfo": oldRecords.String(), "pageindex": page}
		if app {
			record.(map[string]any)["fileInfo"] = appRecords.String()
			record.(map[string]any)["totalNum"] = len(files)
		}
	}
	attributes := map[string]any{"retGcodeFileInfo": record}
	reply := map[string]any{"code": 0, "retGcodeFileInfo": record}
	publications := make([][]byte, 0, 2)
	if app && record != nil {
		attributes["retGcodeFileInfo2"] = native
		catalog := map[string]any{"pFileList": rows, "page_size": len(rows), "total_page": (len(files) + pageSize - 1) / pageSize}
		for key, value := range catalog {
			reply[key] = value
		}
		reply["retGcodeFileInfo2"] = native
		reply["result"] = map[string]any{
			"pFileList": rows, "page_size": len(rows), "total_page": catalog["total_page"],
			"retGcodeFileInfo2": native,
		}
		stockRows := make([]map[string]any, 0, len(rows))
		for _, row := range rows {
			stockRows = append(stockRows, map[string]any{
				"name": row["name"], "path": row["path"], "file_size": row["file_size"],
				"file_create_time": row["file_create_time"], "thumbnail": row["thumbnail"],
			})
		}
		nativeAttrs, err := json.Marshal(map[string]any{
			"pFileList": stockRows, "page_size": catalog["page_size"], "total_page": catalog["total_page"],
		})
		if err != nil || len(nativeAttrs) > maxRPCBody {
			return controlReply(false), nil
		}
		publications = append(publications, nativeAttrs)
	}
	first, err := json.Marshal(attributes)
	if err != nil || len(first) > maxRPCBody {
		return controlReply(false), nil
	}
	if format == filePageLegacySet {
		return controlReply(true), [][]byte{first}
	}
	body, err := json.Marshal(reply)
	if err != nil || len(body) > maxRPCBody {
		return controlReply(false), nil
	}
	return body, append([][]byte{first}, publications...)
}

func legacyCatalogPaths(files []gcodeFile) bool {
	return !slices.ContainsFunc(files, func(file gcodeFile) bool {
		return strings.ContainsAny(file.Path, ":;")
	})
}

func cloudStockThumbnailPath(name string) string {
	return "/mnt/UDISK/creality/local_gcode/original/" + strings.TrimSuffix(name, path.Ext(name)) + ".png"
}

func (d *rpcDispatcher) preview(ctx context.Context, name string) (string, string) {
	if d.cfg.Printer.MediaBaseURL == "" {
		return "", ""
	}
	relative := d.backend.thumbnailPath(ctx, name)
	target := d.previewURL(relative)
	if target == "" {
		return "", ""
	}
	return "humbnail/" + relative, target
}

func (d *rpcDispatcher) previewURL(relative string) string {
	if relative == "" {
		return ""
	}
	segments := strings.Split(relative, "/")
	for i, segment := range segments {
		segments[i] = percentEncode(segment)
	}
	target, err := url.JoinPath(d.cfg.Printer.MediaBaseURL, "gcodes", strings.Join(segments, "/"))
	if err != nil {
		return ""
	}
	return target
}

func (m *moonraker) thumbnailPath(ctx context.Context, name string) string {
	metadata, err := m.gcodeMetadata(ctx, name)
	if err != nil {
		return ""
	}
	return metadata.thumbnailPath()
}

func (metadata gcodeMetadata) thumbnailPath() string {
	if len(metadata.Thumbnails) > 32 {
		return ""
	}
	var selected string
	var pixels, size int
	for _, thumb := range metadata.Thumbnails {
		if !relativeFile(thumb.RelativePath) ||
			thumb.Width <= 0 || thumb.Width > 8192 || thumb.Height <= 0 || thumb.Height > 8192 ||
			thumb.Size <= 0 || thumb.Size > 2*1024*1024 {
			continue
		}
		switch strings.ToLower(path.Ext(thumb.RelativePath)) {
		case ".png", ".jpg", ".jpeg":
		default:
			continue
		}
		area := thumb.Width * thumb.Height
		if area > pixels || (area == pixels && (thumb.Size > size || (thumb.Size == size && thumb.RelativePath > selected))) {
			selected, pixels, size = thumb.RelativePath, area, thumb.Size
		}
	}
	if selected == "" {
		return ""
	}
	return path.Join(path.Dir(metadata.Filename), selected)
}
