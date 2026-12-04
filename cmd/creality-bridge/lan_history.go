package main

import (
	"context"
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
