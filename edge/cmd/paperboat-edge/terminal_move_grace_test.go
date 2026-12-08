package main

import (
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/config"
)

// The terminals still open are moved before the drain ends, whatever the shutdown timeout is.
func TestTerminalMoveGraceIsDerivedFromTheDrainWindow(t *testing.T) {
	for window, want := range map[time.Duration]time.Duration{
		2 * time.Second:   time.Second,
		15 * time.Second:  7500 * time.Millisecond, // a 30 s shutdown timeout
		60 * time.Second:  10 * time.Second,        // the default 2 m shutdown timeout
		150 * time.Second: 10 * time.Second,        // a 5 m shutdown timeout
	} {
		if got := terminalMoveGrace(window); got != want || got >= window {
			t.Errorf("window %v: grace %v, want %v and below the window", window, got, want)
		}
	}
}

// A roll lets open visitor streams (WebSockets) run 60 s before they are cut (2026-11-28 drops).
func TestDefaultDrainWindowIsSixtySeconds(t *testing.T) {
	if got := drainWindowFor(config.DefaultShutdownTimeout); got != time.Minute {
		t.Fatalf("default drain window %v, want 1m", got)
	}
}

// A released edge serves its open streams 30 s (cloudflared's grace period), then closes them cleanly.
func TestReleaseDrainWindowIsThirtySeconds(t *testing.T) {
	if releaseDrainWindow != 30*time.Second {
		t.Fatalf("release drain window %v, want 30s", releaseDrainWindow)
	}
	if got := min(drainWindowFor(config.DefaultShutdownTimeout), releaseDrainWindow); got != 30*time.Second {
		t.Fatalf("release drain %v", got)
	}
}
