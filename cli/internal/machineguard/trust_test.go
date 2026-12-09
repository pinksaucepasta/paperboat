//go:build linux || darwin || windows

package machineguard

import (
	"context"
	"errors"
	"testing"
)

// pb trust reaches the guard running in this process and asks at the screen; without one it is an error, never a
// silent success (DeepSeek P8 #1).
func TestTrustUsesTheRunningGuardWithPrompt(t *testing.T) {
	if err := Trust(context.Background()); !errors.Is(err, ErrNotInProcess) {
		t.Fatalf("Trust without a guard = %v, want ErrNotInProcess", err)
	}
	saved := prepareTrust
	t.Cleanup(func() { prepareTrust = saved; running.Store(nil) })
	var prompted []bool
	prepareTrust = func(_ *guardServer, _ context.Context, cfg Config) error {
		prompted = append(prompted, cfg.promptTrust)
		return nil
	}
	g := &guardServer{cfg: Config{StateDir: t.TempDir()}}
	running.Store(g)
	if err := Trust(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := g.prepareLocalCA(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(prompted) != 2 || !prompted[0] || prompted[1] {
		t.Fatalf("prompt per call = %v, want [true false] (pb trust asks, the start does not)", prompted)
	}
	prepareTrust = func(*guardServer, context.Context, Config) error {
		return trustPending(context.Background(), errors.New("no answer"))
	}
	if err := Trust(context.Background()); !errors.Is(err, ErrTrustPending) {
		t.Fatalf("unanswered prompt = %v, want ErrTrustPending", err)
	}
}
