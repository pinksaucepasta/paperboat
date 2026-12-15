package app

import (
	"context"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/workers"
)

func TestOperationalHealthWorkerCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- operationalHealthWorker(nil, nil)(ctx) }()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("health worker ignored cancellation")
	}
}

func TestWorkerHealthStartupFailureAndRecoverySemantics(t *testing.T) {
	for _, tt := range []struct {
		samples          []workers.ProgressSample
		healthy, warming bool
	}{
		{[]workers.ProgressSample{{State: workers.ProgressUnknown, Warming: true}}, false, true},
		{[]workers.ProgressSample{{State: workers.ProgressRunning, Warming: true}}, false, true},
		{[]workers.ProgressSample{{State: workers.ProgressCurrent, Healthy: true}}, true, false},
		{[]workers.ProgressSample{{State: workers.ProgressRunning, Healthy: true}}, true, false},
		{[]workers.ProgressSample{{State: workers.ProgressStale}}, false, false},
		{[]workers.ProgressSample{{State: workers.ProgressCanceled}}, false, false},
		{[]workers.ProgressSample{{State: workers.ProgressUnknown, Warming: true}, {State: workers.ProgressFailed}}, false, false},
	} {
		healthy, warming := publishWorkerHealth(nil, tt.samples)
		if healthy != tt.healthy || warming != tt.warming {
			t.Fatalf("got healthy=%v warming=%v for %+v", healthy, warming, tt.samples)
		}
	}
}
