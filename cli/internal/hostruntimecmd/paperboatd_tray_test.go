package hostruntimecmd

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

type lockedLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// rootTrayDaemon is a root paperboatd whose outside effects are fakes, with ensureTray replaced by fn.
func rootTrayDaemon(t *testing.T, root bool, fn func(context.Context, statedir.Install) error) (*paperboatd, *lockedLog) {
	t.Helper()
	t.Setenv(usermode.Env, "1") // the test's root/update is this user's: user mode trusts it as the service's own
	d := testPaperboatd(t, &fakePlatform{root: root})
	if root {
		trustedRootForTest(t) // Windows: root\ laid out as paperboatd's (elevated pass)
	}
	log := &lockedLog{}
	d.stderr = log
	d.ensureTray = fn
	d.serve = func(ctx context.Context, _ net.Listener, _ adminapi.Supervisor) error { <-ctx.Done(); return nil }
	d.failClosed = func(context.Context) error { return nil }
	d.notifyReady = func() error { return nil }
	d.runGuard = func(ctx context.Context, _ machineguard.Config) error { <-ctx.Done(); return nil }
	return d, log
}

// Every paperboatd start places the app of the pb that runs: that is how a first install, each update and a rollback
// (a start of the restored pb) leave the matching app in place.
func TestPaperboatdPlacesTheMenuBarAppAtEveryRootStart(t *testing.T) {
	var starts atomic.Int32
	var seen []string
	var mu sync.Mutex
	for range 2 { // two starts: the first install's, and the one after an update or rollback
		d, _ := rootTrayDaemon(t, true, func(_ context.Context, record statedir.Install) error {
			starts.Add(1)
			mu.Lock()
			seen = append(seen, record.LoginUser)
			mu.Unlock()
			return nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); d.run(ctx, nil) }()
		cancel()
		<-done // run waits for its background steps, so the placement has run
	}
	mu.Lock()
	defer mu.Unlock()
	if starts.Load() != 2 || len(seen) != 2 || seen[0] != "alice" || seen[1] != "alice" {
		t.Fatalf("EnsureTray ran %d times for %q, want once per start with the installation's record", starts.Load(), seen)
	}
}

// A failed placement is logged by name and never stops paperboatd: the machine keeps working without its menu.
func TestPaperboatdKeepsServingWhenThePlacementOfTheMenuBarAppFails(t *testing.T) {
	failed := make(chan struct{})
	d, log := rootTrayDaemon(t, true, func(context.Context, statedir.Install) error {
		defer close(failed)
		return errors.New("writing /usr/lib/paperboat/pb-tray: no space left on device")
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); d.run(ctx, nil) }()
	<-failed
	waitFor(t, "the failure in paperboatd's log", func() bool {
		return strings.Contains(log.String(), "menu bar app stopped: writing /usr/lib/paperboat/pb-tray: no space left on device")
	})
	select {
	case <-done:
		t.Fatal("paperboatd stopped because the menu bar app could not be placed")
	default:
	}
	if d.exitCode.Load() != 0 {
		t.Fatalf("exit code %d", d.exitCode.Load())
	}
	cancel()
	<-done
}

// Only the root paperboatd places files under the system folders.
func TestPaperboatdWithoutRootPlacesNoMenuBarApp(t *testing.T) {
	var called atomic.Bool
	d, _ := rootTrayDaemon(t, false, func(context.Context, statedir.Install) error { called.Store(true); return nil })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); d.run(ctx, nil) }()
	cancel()
	<-done
	if called.Load() {
		t.Fatal("a paperboatd without root placed the menu bar app")
	}
}
