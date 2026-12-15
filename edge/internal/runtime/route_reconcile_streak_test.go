package runtime

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/edge/internal/node"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// A route reconcile that keeps failing is one tracker event per streak (routes go stale or missing meanwhile), and the
// next good pass ends it with one recovery record.
func TestRouteReconcileFailureIsOneEventPerStreak(t *testing.T) {
	var recoveries int
	reporter, events, err := reporting.NewRecordingReporter("paperboat-edge", func(f reporting.Fault) {
		if f.StreakFailures > 0 {
			recoveries++
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	state := node.New("edge_1")
	state.MarkReady()
	worker := &RouteWorker{Reporter: reporter, State: state}
	ctx := context.Background()
	broken := errors.New("route snapshot rejected")
	for streak := 1; streak <= 2; streak++ {
		for i := 0; i < 1000; i++ {
			worker.recordReconcile(ctx, broken)
		}
		if got := len(events()); got != streak {
			t.Fatalf("streak %d of 1000 failures: %d events", streak, got)
		}
		worker.recordReconcile(ctx, nil)
		if recoveries != streak {
			t.Fatalf("streak %d: %d recoveries", streak, recoveries)
		}
	}
}
