package app

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/jobmonitor"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/workers"
)

func operationalHealthWorker(reporter *supportreport.Service, monitor *jobmonitor.Monitor, progress ...*workers.Progress) workers.Worker {
	const interval = time.Minute
	var tracker *workers.Progress
	if len(progress) > 0 {
		tracker = progress[0]
	}
	return func(ctx context.Context) error {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			if ctx.Err() != nil {
				return nil
			}
			finishProgress := workers.BeginIteration(ctx, interval)
			samples := tracker.Snapshot()
			workersHealthy, warming := publishWorkerHealth(reporter, samples)
			// Startup is unknown, never a fabricated successful cycle. The monitor's
			// deployment-owned check-in margin must cover the configured startup budget.
			finish := func(bool) {}
			if !warming {
				finish = monitor.Start()
			}
			finishProgress(nil)
			finish(!warming && workersHealthy && ctx.Err() == nil)
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
			}
		}
	}
}

func publishWorkerHealth(reporter *supportreport.Service, samples []workers.ProgressSample) (healthy, warming bool) {
	healthy = true
	failed := false
	for _, sample := range samples {
		reporter.WorkerProgress(sample.Name, sample.State, sample.AgeSeconds)
		if sample.Warming {
			warming = true
		}
		if !sample.Healthy {
			healthy = false
			if !sample.Warming {
				failed = true
			}
		}
	}
	// A known failure must not be hidden by an unrelated warming worker.
	return healthy, warming && !failed
}
