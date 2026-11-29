package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
)

func (d *rpcDispatcher) renameFile(ctx context.Context, source, dest string) bool {
	if !d.cfg.Cloud.FileRename || !relativeFile(source) || !relativeFile(dest) ||
		source == dest || path.Base(dest) != dest || strings.ContainsAny(source+dest, ":;") ||
		!strings.EqualFold(path.Ext(source), ".gcode") || !strings.EqualFold(path.Ext(dest), ".gcode") {
		return false
	}
	files, err := d.backend.gcodeCatalog(ctx)
	if err != nil || slices.ContainsFunc(files, func(file gcodeFile) bool {
		return file.Path == dest || strings.HasPrefix(file.Path, dest+"/")
	}) || !slices.ContainsFunc(files, func(file gcodeFile) bool {
		return file.Path == source && strings.Contains(file.Permissions, "w")
	}) {
		return false
	}
	var status struct {
		PrintStats struct{ State, Filename string } `json:"print_stats"`
	}
	if d.backend.query(ctx, url.Values{"print_stats": {"state,filename,print_duration,info"}}, &status) != nil {
		return false
	}
	job := status.PrintStats
	if _, valid := jobStates[job.State]; !valid || (job.Filename != "" && !relativeFile(job.Filename)) ||
		((job.State == "printing" || job.State == "paused") && (job.Filename == "" || job.Filename == source || job.Filename == dest)) {
		return false
	}
	d.tkCatalog = nil
	body, _ := json.Marshal(map[string]string{"source": "gcodes/" + source, "dest": "gcodes/" + dest})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.backend.baseURL+"/server/files/move", bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.backend.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	type fileItem struct{ Root, Path string }
	var reply struct {
		Result struct {
			Action string
			Item   fileItem
			Source fileItem `json:"source_item"`
		}
	}
	const limit = 16 * 1024
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	return resp.StatusCode == http.StatusOK && err == nil && len(data) <= limit &&
		json.Unmarshal(data, &reply) == nil && reply.Result.Action == "move_file" &&
		reply.Result.Item == (fileItem{"gcodes", dest}) && reply.Result.Source == (fileItem{"gcodes", source})
}
