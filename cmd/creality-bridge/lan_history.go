package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

type lanHistoryRecord struct {
	ID       string `json:"id"`
	Filename string `json:"filename"`
	Start    int64  `json:"starttime"`
	Duration int64  `json:"usagetime"`
	Finished int    `json:"printfinish"`
	Size     int64  `json:"size"`
}

func (l *lanService) history(ctx context.Context) ([]lanHistoryRecord, error) {
	var history struct {
		Jobs []struct {
			ID       string `json:"job_id"`
			Filename string
			Status   string
			Start    float64 `json:"start_time"`
			End      float64 `json:"end_time"`
			Duration float64 `json:"total_duration"`
			Metadata struct{ Size int64 }
		}
	}
	if err := l.backend.fileQuery(ctx, "/server/history/list", url.Values{
		"limit": {"100"}, "order": {"desc"},
	}, &history); err != nil {
		return nil, err
	}
	records := make([]lanHistoryRecord, 0, len(history.Jobs))
	for _, job := range history.Jobs {
		if !relativeFile(job.Filename) || !safeUploadText(job.ID, 128) || job.Status == "in_progress" ||
			job.Start < 0 || job.Start >= 1<<53 || job.End < 0 || job.End >= 1<<53 ||
			job.Duration < 0 || job.Duration >= 1<<31 {
			continue
		}
		duration := job.Duration
		if job.End >= job.Start && job.End-job.Start < 1<<31 {
			duration = job.End - job.Start
		}
		record := lanHistoryRecord{
			ID: job.ID, Filename: gcodeRoot + job.Filename, Start: int64(job.Start),
			Duration: int64(duration), Size: max(job.Metadata.Size, 0),
		}
		if job.Status == "completed" {
			record.Finished = 1
		}
		records = append(records, record)
	}
	return records, nil
}

func (l *lanService) removeHistory(ctx context.Context, raw json.RawMessage) map[string]any {
	var ids []string
	if json.Unmarshal(raw, &ids) != nil || len(ids) == 0 || len(ids) > 100 {
		return lanFailure(400, "Invalid LAN history selection")
	}
	records, err := l.history(ctx)
	if err != nil {
		return lanFailure(503, "Moonraker print history unavailable")
	}
	listed := make(map[string]bool, len(records))
	for _, record := range records {
		listed[record.ID] = true
	}
	for _, id := range ids {
		if !listed[id] {
			return lanFailure(400, "LAN history selection contains an unknown or repeated record")
		}
		delete(listed, id)
	}

	reply := make(map[string]any)
	for _, id := range ids {
		if !l.backend.deleteHistoryJob(ctx, id) {
			reply = lanFailure(503, "Moonraker did not accept a history removal")
			break
		}
	}
	records, err = l.history(ctx)
	if err != nil {
		return lanFailure(503, "Moonraker's updated history is unavailable")
	}
	reply["historyList"] = records
	return reply
}

func (m *moonraker) deleteHistoryJob(ctx context.Context, id string) bool {
	var result struct {
		Deleted []string `json:"deleted_jobs"`
	}
	if err := m.fileRequest(ctx, http.MethodDelete, "/server/history/job", url.Values{"uid": {id}}, &result); err != nil {
		return false
	}
	return len(result.Deleted) == 1 && result.Deleted[0] == id
}
