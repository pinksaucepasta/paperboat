package machineguard

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
)

// paperboatd runs the guard in-process: RunInProcess serves with the fixed socket, state and range until ctx ends.
func TestRunInProcessStartsAndStops(t *testing.T) {
	started := make(chan Config, 1)
	restore, restoreFail := serveInProcess, failClosed
	var events []string
	failClosed = func(context.Context) error { events = append(events, "fail-closed"); return nil }
	serveInProcess = func(ctx context.Context, cfg Config) error {
		events = append(events, "serve")
		started <- cfg
		<-ctx.Done()
		return nil
	}
	t.Cleanup(func() { serveInProcess, failClosed = restore, restoreFail })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- RunInProcess(ctx, Config{}) }()
	var cfg Config
	select {
	case cfg = <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the guard did not start")
	}
	if cfg.Socket != DefaultSocket() || cfg.StateDir != DefaultStateDir || cfg.LoopbackCIDR != machineloopback.DefaultCIDR {
		t.Fatalf("config = %+v", cfg)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the guard did not stop with its context")
	}
	// L9 D1: fail closed before any socket is bound and again after the guard stopped.
	if got := strings.Join(events, ","); got != "fail-closed,serve,fail-closed" {
		t.Fatalf("events = %s", got)
	}
	failure := errors.New("rules failed")
	serveInProcess = func(context.Context, Config) error { return failure }
	if err := RunInProcess(context.Background(), Config{Socket: "/tmp/x.sock"}); !errors.Is(err, failure) {
		t.Fatalf("a serve failure was not returned: %v", err)
	}
}

// A fresh install has no recorded local access domain: RunInProcess discovers it from the control URL; a recorded one
// (or one given) is used without a network call.
func TestRunInProcessLearnsTheBrowserDomain(t *testing.T) {
	restore, restoreFail, restoreDiscover := serveInProcess, failClosed, discoverDomain
	t.Cleanup(func() { serveInProcess, failClosed, discoverDomain = restore, restoreFail, restoreDiscover })
	failClosed = func(context.Context) error { return nil }
	var served Config
	serveInProcess = func(_ context.Context, cfg Config) error { served = cfg; return nil }
	var asked []string
	discoverDomain = func(_ context.Context, controlURL string) (string, error) {
		asked = append(asked, controlURL)
		return "local.example.test", nil
	}
	state := t.TempDir()
	if err := RunInProcess(context.Background(), Config{StateDir: state, ControlURL: "https://api.example.test"}); err != nil {
		t.Fatal(err)
	}
	if served.BrowserDomain != "local.example.test" || len(asked) != 1 || asked[0] != "https://api.example.test" {
		t.Fatalf("served %q, discovery calls %v", served.BrowserDomain, asked)
	}
	if err := RunInProcess(context.Background(), Config{StateDir: state, BrowserDomain: "given.example.test", ControlURL: "https://api.example.test"}); err != nil || served.BrowserDomain != "given.example.test" || len(asked) != 1 {
		t.Fatalf("a given domain still discovered: %v %q %v", err, served.BrowserDomain, asked)
	}
	discoverDomain = func(context.Context, string) (string, error) { return "", errors.New("offline") }
	if err := RunInProcess(context.Background(), Config{StateDir: state, ControlURL: "https://api.example.test"}); err == nil || !strings.Contains(err.Error(), "local access domain") {
		t.Fatalf("a failed discovery = %v", err)
	}
}

// A container without nft or CAP_NET_ADMIN has no fail-closed rules: its guard still serves (Serve's applyRules
// falls back once). A system guard whose rules fail never serves unprotected.
func TestRunInProcessFailClosedErrorStopsOnlyASystemGuard(t *testing.T) {
	restore, restoreFail := serveInProcess, failClosed
	t.Cleanup(func() { serveInProcess, failClosed = restore, restoreFail })
	failClosed = func(context.Context) error { return errors.New("nft: not found") }
	served := 0
	serveInProcess = func(context.Context, Config) error { served++; return nil }
	if err := RunInProcess(context.Background(), Config{Container: true, StateDir: t.TempDir()}); err != nil || served != 1 {
		t.Fatalf("container guard: err=%v served=%d", err, served)
	}
	if err := RunInProcess(context.Background(), Config{StateDir: t.TempDir()}); err == nil || served != 1 {
		t.Fatalf("system guard: err=%v served=%d", err, served)
	}
}
