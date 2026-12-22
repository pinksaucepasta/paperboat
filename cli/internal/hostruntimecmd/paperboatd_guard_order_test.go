package hostruntimecmd

import (
	"context"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// The machine guard's rules are in place before anything that can block or expose the machine starts: the container's
// sshd (which may install a package), the login user's state, the sessions child and the host child (enrollment,
// pairing). Main's TestForegroundStartsTheGuardBeforePairingAndOwners, on paperboatd's own start path.
func TestPaperboatdStartsTheGuardBeforeSSHDSessionsAndHost(t *testing.T) {
	platform := &fakePlatform{root: true}
	d := testPaperboatd(t, platform)
	d.container = true
	guardConfig := make(chan machineguard.Config, 1)
	d.failClosed = func(context.Context) error { platform.record("guard fail-closed"); return nil }
	d.notifyReady = func() error { platform.record("ready"); return nil }
	d.runGuard = func(ctx context.Context, cfg machineguard.Config) error {
		platform.record("guard")
		guardConfig <- cfg
		<-ctx.Done()
		return nil
	}
	d.started = func(context.Context) { platform.record("container sshd") }
	ctx, cancel := context.WithCancel(t.Context())
	var background sync.WaitGroup
	start := func(_ string, fn func(context.Context) error) {
		background.Add(1)
		go func() { defer background.Done(); _ = fn(ctx) }()
	}
	hostDone := d.startInOrder(ctx, start)
	select {
	case cfg := <-guardConfig:
		if !cfg.Container {
			t.Fatal("the container's guard did not run in container mode")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the machine guard never started")
	}
	waitFor(t, "the host child", func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) == 1 })
	cancel()
	<-hostDone
	background.Wait()
	calls, _, _ := platform.snapshot()
	order := []string{"guard fail-closed", "ready", "container sshd", "userdir ensure", "start-sessions", "start-host"}
	last := -1
	for _, call := range order {
		at := slices.Index(calls, call)
		if at <= last {
			t.Fatalf("%q out of order (want %q): %q", call, order, calls)
		}
		last = at
	}
	if slices.Index(calls, "guard") < slices.Index(calls, "guard fail-closed") {
		t.Fatalf("the guard served before its fail-closed rules: %q", calls)
	}
}

// A container's paperboatd that is not root (docker run --user) runs the guard, which checks callers itself, and loads no
// firewall rules: only root can.
func TestPaperboatdWithoutRootRunsTheGuardWithoutRules(t *testing.T) {
	platform := &fakePlatform{}
	d := testPaperboatd(t, platform)
	d.container = true
	d.failClosed = func(context.Context) error { platform.record("guard fail-closed"); return nil }
	d.notifyReady = func() error { platform.record("ready"); return nil }
	guarded := make(chan struct{})
	d.runGuard = func(ctx context.Context, _ machineguard.Config) error {
		platform.record("guard")
		close(guarded)
		<-ctx.Done()
		return nil
	}
	d.started = func(context.Context) { platform.record("container sshd") }
	admin, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); d.run(ctx, admin) }()
	waitFor(t, "the host child", func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) == 1 })
	<-guarded
	cancel()
	<-done
	calls, _, _ := platform.snapshot()
	if !slices.Contains(calls, "guard") || slices.Contains(calls, "guard fail-closed") || !slices.Contains(calls, "container sshd") {
		t.Fatalf("a non-root paperboatd ran %q", calls)
	}
}

// OpUninstall stops the in-process machine guard (after the children that use it) and answers only once it is
// down: the root CLI's machineguard.Purge then removes its rules, trust and state, and refuses while a guard serves.
func TestUninstallStopsTheMachineGuardBeforeAnswering(t *testing.T) {
	platform := &fakePlatform{root: true}
	d := testPaperboatd(t, platform)
	d.failClosed = func(context.Context) error { return nil }
	d.notifyReady = func() error { return nil }
	d.runGuard = func(ctx context.Context, _ machineguard.Config) error {
		<-ctx.Done()
		platform.record("guard stopped")
		return nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var background sync.WaitGroup
	start := func(_ string, fn func(context.Context) error) {
		background.Add(1)
		go func() { defer background.Done(); _ = fn(ctx) }()
	}
	hostDone := d.startInOrder(ctx, start)
	waitFor(t, "the host child", func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) == 1 })
	if err := d.Uninstall(ctx); err != nil {
		t.Fatal(err)
	}
	calls, _, _ := platform.snapshot()
	if stopped := slices.Index(calls, "guard stopped"); stopped < 0 || stopped < slices.Index(calls, "stop-sessions") {
		t.Fatalf("uninstall answered before the guard stopped after the children: %q", calls)
	}
	if err := d.Uninstall(ctx); err != nil { // a retried uninstall finds the guard already down
		t.Fatal(err)
	}
	cancel()
	<-hostDone
	background.Wait()
}
