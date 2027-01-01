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

// A roll lets open visitor streams (WebSockets) run 60 s before they are cut.
func TestDefaultDrainWindowIsSixtySeconds(t *testing.T) {
	if got := drainWindowFor(config.DefaultShutdownTimeout); got != time.Minute {
		t.Fatalf("default drain window %v, want 1m", got)
	}
}

func TestStopBound(t *testing.T) {
	if got := drainWindowFor(stopBound(config.DefaultShutdownTimeout, true)); got != 5*time.Second {
		t.Errorf("drain in front of a server = %s", got)
	}
	if got := stopBound(config.DefaultShutdownTimeout, false); got != config.DefaultShutdownTimeout {
		t.Errorf("bound of an edge alone = %s", got)
	}
	if got := stopBound(time.Second, true); got != time.Second {
		t.Errorf("a shorter bound grew to %s", got)
	}
}
