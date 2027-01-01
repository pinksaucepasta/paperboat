package app

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/workers"
)

// operationalHealthWorker publishes how every worker is doing as metrics, once a minute.
func operationalHealthWorker(reporter *supportreport.Service, tracker *workers.Progress) workers.Worker {
	const interval = time.Minute
	return func(ctx context.Context) error {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for ctx.Err() == nil {
			finish := workers.BeginIteration(ctx, interval)
			for _, sample := range tracker.Snapshot() {
				reporter.WorkerProgress(sample.Name, sample.State, sample.AgeSeconds)
			}
			finish(nil)
			select {
			case <-ctx.Done():
			case <-ticker.C:
			}
		}
		return nil
	}
}
