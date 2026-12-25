package bandwidthgate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type recordCounter struct {
	mu     sync.Mutex
	counts map[string]int
}

func (h *recordCounter) Enabled(context.Context, slog.Level) bool { return true }
func (h *recordCounter) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.counts[r.Level.String()+" "+r.Message]++
	return nil
}
func (h *recordCounter) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recordCounter) WithGroup(string) slog.Handler      { return h }
func (h *recordCounter) count(key string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.counts[key]
}

// While billing cannot answer, the gate fails open (our failure must not disrupt users) and the tracker hears of it
// once per streak, not once per account or lookup; the first lookup that answers ends the streak.
func TestGateOutageFailsOpenAndReportsOncePerStreak(t *testing.T) {
	h := &recordCounter{counts: map[string]int{}}
	previous := slog.Default()
	slog.SetDefault(slog.New(h))
	t.Cleanup(func() { slog.SetDefault(previous) })
	var down atomic.Bool
	down.Store(true)
	g := &Gate{timeout: time.Second}
	g.lookup = func(context.Context, string, time.Time) (bool, error) {
		if down.Load() {
			return false, errors.New("database unavailable")
		}
		return true, nil
	}
	settle := func() {
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			g.mu.Lock()
			busy := len(g.refreshing)
			g.mu.Unlock()
			if busy == 0 {
				return
			}
		}
		t.Fatal("background lookups did not finish")
	}
	ctx := context.Background()
	for i := 0; i < 1000; i++ {
		if g.Denied(ctx, fmt.Sprintf("usr_%04d", i), time.Now()) {
			t.Fatal("a billing outage denied an account")
		}
	}
	settle()
	if got := h.count("ERROR operation failed"); got != 1 {
		t.Fatalf("1000 failed lookups: %d tracker reports, want 1", got)
	}
	down.Store(false)
	if !g.Denied(ctx, "usr_recovered", time.Now()) {
		t.Fatal("a working lookup was not enforced")
	}
	settle()
	if got := h.count("INFO failure streak ended"); got != 1 {
		t.Fatalf("recovery records %d, want 1", got)
	}
}
