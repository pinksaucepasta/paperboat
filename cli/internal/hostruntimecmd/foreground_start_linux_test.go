//go:build linux

package hostruntimecmd

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestNoSystemdFollowsTheSystemdRunDirectory(t *testing.T) {
	old := systemdRunDir
	t.Cleanup(func() { systemdRunDir = old })
	systemdRunDir = filepath.Join(t.TempDir(), "system")
	if !NoSystemd() {
		t.Fatal("a machine without /run/systemd/system (a stock container) was taken to run systemd")
	}
	if err := os.Mkdir(systemdRunDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if NoSystemd() {
		t.Fatal("a machine running systemd was taken to have no init")
	}
}

// One supervisor per machine: while one holds the lock, ForegroundRunning says so and a second cannot take it.
func TestForegroundLockAllowsOneSupervisor(t *testing.T) {
	old := foregroundLockPath
	t.Cleanup(func() { foregroundLockPath = old })
	foregroundLockPath = filepath.Join(t.TempDir(), "foreground.lock")
	if ForegroundRunning() {
		t.Fatal("running before any supervisor started")
	}
	first, held, _ := lockForeground()
	if !held || first == nil {
		t.Fatal("the first supervisor did not get the lock")
	}
	if !ForegroundRunning() {
		t.Fatal("a running supervisor was not seen")
	}
	if second, held, _ := lockForeground(); held || second != nil {
		t.Fatal("a second supervisor got the lock")
	}
	first.Close()
	if ForegroundRunning() {
		t.Fatal("still running after the supervisor stopped")
	}
}

// A /run that cannot hold the lock file (read-only root) does not stop the supplied image's entrypoint.
func TestForegroundLockSkippedWhenUnwritable(t *testing.T) {
	old := foregroundLockPath
	t.Cleanup(func() { foregroundLockPath = old })
	foregroundLockPath = filepath.Join(t.TempDir(), "missing", "foreground.lock")
	if lock, held, _ := lockForeground(); !held || lock != nil {
		t.Fatal("an unwritable lock path refused the supervisor")
	}
}

// The detached start runs pb daemon --foreground in its own session (so the installer's shell exiting or its
// terminal hanging up does not stop it), with the token only in its environment and its output in the log file.
func TestStartDetachedForegroundRunsInANewSessionWithTheCredential(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "pb")
	report := filepath.Join(dir, "report")
	script := "#!/bin/sh\n" +
		"printf '%s|%s|%s|%s|%s\\n' \"$1 $2\" \"$PAPERBOAT_ENROLLMENT_CREDENTIAL\" \"$PAPERBOAT_CONTROL_URL\" \"$(cut -d' ' -f6 /proc/$$/stat)\" \"$(umask)\" > " + report + "\n" +
		"echo daemon-output\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "daemon.log")
	previous := syscall.Umask(0o077) // a hand-run pb pair from a restrictive shell
	exited, err := startDetachedForeground(fake, "https://control.example", "SECRETTOKEN", logPath)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the fake daemon did not finish")
	}
	syscall.Umask(previous)
	body, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Split(strings.TrimSpace(string(body)), "|")
	if len(fields) != 5 || strings.TrimLeft(fields[4], "0") != "22" || fields[0] != "daemon --foreground" || fields[1] != "SECRETTOKEN" || fields[2] != "https://control.example" {
		t.Fatalf("child saw %q", fields)
	}
	own, _ := unix.Getsid(0)
	if session, _ := strconv.Atoi(fields[3]); session == 0 || session == own {
		t.Fatalf("child session %q is the caller's (%d): not detached", fields[3], own)
	}
	if logBody, _ := os.ReadFile(logPath); !strings.Contains(string(logBody), "daemon-output") {
		t.Fatalf("log = %q", logBody)
	}
	if info, _ := os.Stat(logPath); info.Mode().Perm() != 0o600 {
		t.Fatalf("log mode = %v", info.Mode().Perm())
	}
}

// A daemon that stops before the machine is enrolled ends the wait at once, not after the whole limit.
func TestAwaitForegroundEnrolledReportsAnEarlyExit(t *testing.T) {
	oldLock, oldRuntime := foregroundLockPath, foregroundRuntime
	t.Cleanup(func() { foregroundLockPath, foregroundRuntime = oldLock, oldRuntime })
	foregroundLockPath, foregroundRuntime = filepath.Join(t.TempDir(), "lock"), t.TempDir()
	exited := make(chan error, 1)
	exited <- nil
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := awaitForegroundEnrolled(ctx, exited)
	if err == nil || !strings.Contains(err.Error(), "stopped before the machine was added") {
		t.Fatalf("err = %v", err)
	}
}

// A machine whose supervisor already runs gets no second daemon.
func TestStartForegroundDaemonLeavesARunningSupervisor(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("the start needs root")
	}
	old := foregroundLockPath
	t.Cleanup(func() { foregroundLockPath = old })
	foregroundLockPath = filepath.Join(t.TempDir(), "lock")
	lock, _, _ := lockForeground()
	defer lock.Close()
	var out strings.Builder
	if err := StartForegroundDaemon(t.Context(), "SECRETTOKEN", "", &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "already running") {
		t.Fatalf("message = %q", out.String())
	}
}
