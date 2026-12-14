package hostruntimecmd

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

type fakeWatchdog struct {
	interval time.Duration
	pings    atomic.Int32
}

func (f *fakeWatchdog) WatchdogInterval() time.Duration { return f.interval }
func (f *fakeWatchdog) Watchdog() error                 { f.pings.Add(1); return nil }

// Root paperboatd pings systemd's watchdog every interval after READY and stops with its context.
func TestPaperboatdPingsTheWatchdogAfterReady(t *testing.T) {
	platform := &fakePlatform{root: true}
	d := testPaperboatd(t, platform)
	fake := &fakeWatchdog{interval: 10 * time.Millisecond}
	d.newWatchdog = func() (watchdogNotifier, error) { return fake, nil }
	d.failClosed = func(context.Context) error { return nil }
	d.notifyReady = func() error { return nil }
	// The real guard would change this machine's firewall and trust store.
	d.runGuard = func(ctx context.Context, _ machineguard.Config) error { <-ctx.Done(); return nil }
	ctx, cancel := context.WithCancel(t.Context())
	var background sync.WaitGroup
	start := func(_ string, fn func(context.Context) error) {
		background.Add(1)
		go func() { defer background.Done(); _ = fn(ctx) }()
	}
	d.startInOrder(ctx, start)
	waitFor(t, "three watchdog pings", func() bool { return fake.pings.Load() >= 3 })
	cancel()
	background.Wait()
	after := fake.pings.Load()
	time.Sleep(50 * time.Millisecond)
	if fake.pings.Load() != after {
		t.Fatal("the watchdog kept pinging after the context ended")
	}
}

// Without a watchdog (interval 0: user mode, a container) nothing is started.
func TestPaperboatdStartsNoWatchdogWithoutInterval(t *testing.T) {
	d := testPaperboatd(t, &fakePlatform{})
	d.newWatchdog = func() (watchdogNotifier, error) { return &fakeWatchdog{}, nil }
	d.startWatchdog(func(string, func(context.Context) error) { t.Fatal("started a watchdog loop") })
}
