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
	if cfg.Socket != DefaultSocket || cfg.StateDir != DefaultStateDir || cfg.LoopbackCIDR != machineloopback.DefaultCIDR {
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
