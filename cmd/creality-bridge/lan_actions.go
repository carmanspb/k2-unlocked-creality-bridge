package main

import "context"

type lanAction struct {
	lease   *actionLease
	request lanRequest
	phase   int
}

func (l *lanService) runActions(ctx context.Context, requests <-chan lanAction, replies chan<- map[string]any, done chan<- struct{}) {
	defer close(done)
	var printMatch lanPrintMatch
	var generation uint64
	for {
		select {
		case <-ctx.Done():
			return
		case job, ok := <-requests:
			if !ok {
				return
			}
			if generation != job.lease.epoch {
				printMatch = lanPrintMatch{}
				generation = job.lease.epoch
			}
			var reply map[string]any
			if job.lease.ctx.Err() != nil {
				reply = lanFailure(409, "Pending command cancelled by Stop")
			} else {
				reply = l.request(job.lease.ctx, job.request, &printMatch)
			}
			if reply != nil && job.phase != 0 && reply["err"] != nil {
				reply["feedState"] = l.filamentReadback()
			}
			job.lease.release()
			if reply != nil {
				select {
				case replies <- reply:
				case <-ctx.Done():
					return
				}
			}
		}
	}
}
