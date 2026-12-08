//go:build linux

package hostruntimecmd

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fakeGuardExecutable(t *testing.T) (string, string) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "pbg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	record := filepath.Join(dir, "args")
	script := filepath.Join(dir, "pb")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho \"$@\" >> "+record+"\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return script, record
}

// pb daemon --foreground (root) starts the machine guard in container mode, so local access has its listeners.
func TestForegroundSupervisorStartsTheContainerGuard(t *testing.T) {
	defer func(previous func() int) { foregroundGuardEUID = previous }(foregroundGuardEUID)
	foregroundGuardEUID = func() int { return 0 }
	script, record := fakeGuardExecutable(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := startForegroundGuard(ctx, script, "https://rehearsal.example", nil, io.Discard)
	deadline := time.Now().Add(10 * time.Second)
	var args []byte
	for time.Now().Before(deadline) {
		if args, _ = os.ReadFile(record); len(args) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if want := "daemon machine-guard run --container --control-url https://rehearsal.example"; strings.TrimSpace(string(args)) != want {
		t.Fatalf("guard started with %q, want %q", args, want)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(foregroundStopLimit + 5*time.Second):
		t.Fatal("the container guard did not stop with the supervisor")
	}
}

// A non-root container is unsupported: no guard is started.
func TestForegroundSupervisorStartsNoGuardWhenNotRoot(t *testing.T) {
	defer func(previous func() int) { foregroundGuardEUID = previous }(foregroundGuardEUID)
	foregroundGuardEUID = func() int { return 1000 }
	script, record := fakeGuardExecutable(t)
	<-startForegroundGuard(t.Context(), script, "https://rehearsal.example", nil, io.Discard)
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(record); err == nil {
		t.Fatal("a non-root supervisor started the machine guard")
	}
}
