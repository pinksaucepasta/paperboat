package machineguard

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
)

// paperboatd runs the guard in-process: RunInProcess serves with the fixed socket, state and range until ctx ends.
func TestRunInProcessStartsAndStops(t *testing.T) {
	started := make(chan Config, 1)
	restore := serveInProcess
	serveInProcess = func(ctx context.Context, cfg Config) error {
		started <- cfg
		<-ctx.Done()
		return nil
	}
	t.Cleanup(func() { serveInProcess = restore })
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
	failure := errors.New("rules failed")
	serveInProcess = func(context.Context, Config) error { return failure }
	if err := RunInProcess(context.Background(), Config{Socket: "/tmp/x.sock"}); !errors.Is(err, failure) {
		t.Fatalf("a serve failure was not returned: %v", err)
	}
}
