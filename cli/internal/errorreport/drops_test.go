package errorreport

import (
	"context"
	"testing"
)

func TestReporterCountsHeldBackErrorEvents(t *testing.T) {
	reporter := newSignalReporter("https://public@example.invalid/1", "paperboat-test", &recordingTransport{}, false, false, 0)
	defer reporter.Flush(context.Background())
	// One fault repeats: three are sent, the flood limit holds the rest.
	for range 5 {
		reporter.Capture(context.Background(), "pb", "start_failed")
	}
	if flood, rate := reporter.ErrorsFloodLimited(), reporter.ErrorsRateLimited(); flood != 2 || rate != 0 {
		t.Fatalf("flood=%d rate=%d, want 2 0", flood, rate)
	}
	// A different fault passes the flood limit and meets the per-minute limit.
	reporter.Capture(context.Background(), "pb", "shutdown_failed")
	if flood, rate := reporter.ErrorsFloodLimited(), reporter.ErrorsRateLimited(); flood != 2 || rate != 1 {
		t.Fatalf("flood=%d rate=%d, want 2 1", flood, rate)
	}
	var disabled *Reporter
	if disabled.ErrorsFloodLimited() != 0 || (&Reporter{}).ErrorsRateLimited() != 0 || (&Reporter{}).ErrorsFloodLimited() != 0 {
		t.Fatal("a disabled reporter counts drops")
	}
}
