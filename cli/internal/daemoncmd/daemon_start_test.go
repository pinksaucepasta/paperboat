package daemoncmd

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

func TestDaemonStartStartsWaitsAndReturns(t *testing.T) {
	running, ready, spawned := false, false, 0
	checks := 0
	s := daemonStarter{
		running: func() bool { return running },
		spawn:   func() error { spawned++; running = true; return nil },
		ready: func() bool {
			checks++
			if checks > 3 {
				ready = true
			}
			return ready
		},
		logPath: "/tmp/paperboat-daemon.log",
	}
	var out bytes.Buffer
	if err := s.start(context.Background(), &out, 5*time.Second, 10*time.Millisecond); err != nil || spawned != 1 || !strings.Contains(out.String(), "Paperboat daemon is running") {
		t.Fatalf("start: %v, spawned %d, %q", err, spawned, out.String())
	}
	// Idempotent: a running, ready daemon is left alone.
	out.Reset()
	if err := s.start(context.Background(), &out, 5*time.Second, 10*time.Millisecond); err != nil || spawned != 1 || !strings.Contains(out.String(), "already running") {
		t.Fatalf("again: %v, spawned %d, %q", err, spawned, out.String())
	}
}

func TestDaemonStartTimesOutWithTheReason(t *testing.T) {
	running := false
	s := daemonStarter{running: func() bool { return running }, spawn: func() error { running = true; return nil }, ready: func() bool { return false }, logPath: "/tmp/d.log"}
	err := s.start(context.Background(), &bytes.Buffer{}, 50*time.Millisecond, 10*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "did not load the recipe ENV") || !strings.Contains(err.Error(), "/tmp/d.log") {
		t.Fatalf("timeout: %v", err)
	}
	dead := daemonStarter{running: func() bool { return false }, spawn: func() error { return nil }, ready: func() bool { return true }, logPath: "/tmp/d.log"}
	if err := dead.start(context.Background(), &bytes.Buffer{}, 50*time.Millisecond, 10*time.Millisecond); err == nil || !strings.Contains(err.Error(), "exited while starting") {
		t.Fatalf("exited: %v", err)
	}
}
