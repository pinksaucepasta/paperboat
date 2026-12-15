package main

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// A mesh link or lease that keeps failing is one tracker event per streak, ended by one recovery record; another
// peer's failure still gets through.
func TestRelayStreaksReportOncePerStreak(t *testing.T) {
	var recoveries int
	reporter, events, err := reporting.NewRecordingReporter("paperboat-relay", func(f reporting.Fault) {
		if f.StreakFailures > 0 {
			recoveries++
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	refused := errors.New("peer refused the mesh link")
	for i := 0; i < 1000; i++ {
		reportStreak(ctx, reporter, "relay_b", "relay_mesh", refused)
		reportStreak(ctx, reporter, "", "relay_lease", refused)
	}
	if got := len(events()); got != 2 {
		t.Fatalf("1000 mesh and lease failures: %d events, want 2", got)
	}
	reportStreak(ctx, reporter, "relay_c", "relay_mesh", refused)
	if got := len(events()); got != 3 {
		t.Fatalf("another peer: %d events, want 3", got)
	}
	reportStreak(ctx, reporter, "relay_b", "relay_mesh", nil)
	reportStreak(ctx, reporter, "relay_b", "relay_mesh", nil)
	reportStreak(ctx, reporter, "", "relay_lease", nil)
	if recoveries != 2 {
		t.Fatalf("recoveries=%d, want 2", recoveries)
	}
}
