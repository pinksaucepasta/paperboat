//go:build linux || darwin

package daemoncmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

func covR2HostChildBWaitForFile(t *testing.T, path string) string {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		data, err := os.ReadFile(path)
		if err == nil && len(data) > 0 {
			return string(data)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("file %s never appeared", path)
	return ""
}

// startSessionsDetached must exec `pb daemon __sessions` in its own session with /dev/null stdio,
// return promptly while that process sleeps, and pass exactly those arguments.
func TestCovR2HostChildBStartSessionsDetachedRunsDetached(t *testing.T) {
	dir := shorttemp.Dir(t)
	argsPath := filepath.Join(dir, "args.txt")
	pidPath := filepath.Join(dir, "pid.txt")
	scriptPath := filepath.Join(dir, "fake-pb")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > %s\nprintf '%%s' \"$$\" > %s\nsleep 5\n", strconv.Quote(argsPath), strconv.Quote(pidPath))
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	if err := startSessionsDetached(context.Background(), scriptPath); err != nil {
		t.Fatalf("startSessionsDetached: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("startSessionsDetached took %s while the child sleeps 5s; want a prompt return", elapsed)
	}

	pid, err := strconv.Atoi(strings.TrimSpace(covR2HostChildBWaitForFile(t, pidPath)))
	if err != nil {
		t.Fatalf("child pid: %v", err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-pid, syscall.SIGKILL) // the child's own process group (it is the session leader)
		_ = syscall.Kill(pid, syscall.SIGKILL)
	})

	if got := covR2HostChildBWaitForFile(t, argsPath); got != "daemon\n__sessions\n" {
		t.Fatalf("child args = %q, want %q", got, "daemon\n__sessions\n")
	}

	if runtime.GOOS == "linux" {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			t.Fatal(err)
		}
		text := string(stat)
		fields := strings.Fields(text[strings.LastIndex(text, ")")+1:])
		// After comm: state, ppid, pgrp, session. A setsid child leads its own session.
		session, err := strconv.Atoi(fields[3])
		if err != nil {
			t.Fatalf("session field %q: %v", fields[3], err)
		}
		if session != pid {
			t.Fatalf("child session = %d, pid = %d; want the child leading its own session", session, pid)
		}
		for fd := 0; fd <= 2; fd++ {
			target, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%d", pid, fd))
			if err != nil {
				t.Fatal(err)
			}
			if target != os.DevNull {
				t.Fatalf("child fd %d = %q, want %q", fd, target, os.DevNull)
			}
		}
	}
}

// A missing executable surfaces the Start failure instead of being swallowed.
func TestCovR2HostChildBStartSessionsDetachedSurfacesStartFailure(t *testing.T) {
	err := startSessionsDetached(context.Background(), filepath.Join(shorttemp.Dir(t), "missing-pb"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want os.ErrNotExist from the failed Start", err)
	}
}
