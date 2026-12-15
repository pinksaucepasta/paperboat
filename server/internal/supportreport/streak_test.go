package supportreport

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// CountingHandler counts records by level and message; tests use it as slog's default to count what a failure path
// sends (an Error record without a bound reporter is what the log bridge turns into a tracker event).
type countingHandler struct {
	mu     sync.Mutex
	counts map[string]int
}

func (h *countingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *countingHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.counts[r.Level.String()+" "+r.Message]++
	return nil
}
func (h *countingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *countingHandler) WithGroup(string) slog.Handler      { return h }

func (h *countingHandler) count(key string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.counts[key]
}

// A failure repeated 1000 times is captured once per streak; its end is one info record; another key still gets through.
func TestCaptureStreakOncePerStreak(t *testing.T) {
	h := &countingHandler{counts: map[string]int{}}
	previous := slog.Default()
	slog.SetDefault(slog.New(h))
	t.Cleanup(func() { slog.SetDefault(previous) })
	var streaks reporting.Streaks
	ctx := context.Background()
	broken := errors.New("database refused the lookup")
	for streak := 1; streak <= 2; streak++ {
		captured := 0
		for i := 0; i < 1000; i++ {
			if CaptureStreak(ctx, &streaks, "a", "service_lifecycle", "service_error", "service_failed", broken) {
				captured++
			}
		}
		if captured != 1 || h.count("ERROR operation failed") != streak {
			t.Fatalf("streak %d: captured %d, error records %d", streak, captured, h.count("ERROR operation failed"))
		}
		if EndStreak(ctx, &streaks, "a", "service_lifecycle") != 1000 || EndStreak(ctx, &streaks, "a", "service_lifecycle") != 0 {
			t.Fatal("a streak ends once, with its failure count")
		}
	}
	if !CaptureStreak(ctx, &streaks, "b", "service_lifecycle", "service_error", "service_failed", broken) {
		t.Fatal("another key's failure was held back")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if CaptureStreak(canceled, &streaks, "c", "service_lifecycle", "service_error", "service_failed", broken) {
		t.Fatal("a canceled request counted as a failure")
	}
	if h.count("INFO failure streak ended") != 2 {
		t.Fatalf("recovery records %d, want 2", h.count("INFO failure streak ended"))
	}
}
