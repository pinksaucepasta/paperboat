package daemoncmd

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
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
	if err := s.start(context.Background(), &out, 5*time.Second, 10*time.Millisecond); err != nil || spawned != 1 || !strings.Contains(out.String(), "loading the recipe ENV") {
		t.Fatalf("start: %v, spawned %d, %q", err, spawned, out.String())
	}
	// Idempotent: a running, ready daemon is left alone.
	out.Reset()
	if err := s.start(context.Background(), &out, 5*time.Second, 10*time.Millisecond); err != nil || spawned != 1 || out.Len() != 0 {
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

// pb daemon start is the one command that brings a machine online: it undoes pb daemon stop, says so, and says
// nothing changed when Paperboat already ran. In a container without an init a stopped daemon that still runs is not
// started a second time.
func TestDaemonStartUndoesTheOwnersStop(t *testing.T) {
	originalDo, originalCall, originalManaged := adminDo, adminCall, managedByService
	t.Cleanup(func() { adminDo, adminCall, managedByService = originalDo, originalCall, originalManaged })
	for _, managed := range []bool{true, false} {
		managedByService = func() bool { return managed }
		online := false
		adminCall = func(context.Context, adminapi.Request) (adminapi.Response, error) {
			result, _ := json.Marshal(adminapi.Status{Online: online, HostRunning: online, HostReady: online})
			return adminapi.Response{OK: true, Result: result}, nil
		}
		adminDo = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
			online = online || request.Op == adminapi.OpOnline
			return adminapi.Response{OK: true}, nil
		}
		for _, want := range []string{"this machine is online", "already running"} {
			command := NewCommand()
			var stdout bytes.Buffer
			command.SetOut(&stdout)
			command.SetErr(new(bytes.Buffer))
			command.SetArgs([]string{"start", "--config", filepath.Join(t.TempDir(), "config.json")})
			if err := command.ExecuteContext(t.Context()); err != nil || !online || !strings.Contains(stdout.String(), want) {
				t.Fatalf("managed=%v: err=%v online=%v stdout=%q, want %q", managed, err, online, stdout.String(), want)
			}
		}
	}
}
