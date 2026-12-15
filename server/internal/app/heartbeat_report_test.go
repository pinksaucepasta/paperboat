package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/servernodes"
)

type levelCounter struct {
	mu     sync.Mutex
	counts map[string]int
}

func (h *levelCounter) Enabled(context.Context, slog.Level) bool { return true }
func (h *levelCounter) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.counts[r.Level.String()+" "+r.Message]++
	return nil
}
func (h *levelCounter) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *levelCounter) WithGroup(string) slog.Handler      { return h }

// A heartbeat that keeps failing is one tracker report per streak, ended by the next recorded beat; an operator's
// removal is no failure.
func TestHeartbeatFailureIsOneReportPerStreak(t *testing.T) {
	h := &levelCounter{counts: map[string]int{}}
	previous := slog.Default()
	slog.SetDefault(slog.New(h))
	t.Cleanup(func() { slog.SetDefault(previous) })
	beat := reportHeartbeat(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	down := errors.New("database unavailable")
	for streak := 1; streak <= 2; streak++ {
		for i := 0; i < 1000; i++ {
			beat(down)
		}
		beat(nil)
		if h.counts["ERROR operation failed"] != streak || h.counts["INFO failure streak ended"] != streak {
			t.Fatalf("streak %d: %v", streak, h.counts)
		}
	}
	beat(servernodes.ErrRemoved)
	if h.counts["ERROR operation failed"] != 2 {
		t.Fatalf("a removed node was reported as a failure: %v", h.counts)
	}
}
