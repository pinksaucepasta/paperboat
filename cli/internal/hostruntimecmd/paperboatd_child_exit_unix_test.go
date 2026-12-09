//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// A child whose context ends takes its helpers with it: RunUserDir returns promptly and leaves no process behind,
// even when a helper still holds the output pipe (before: only the direct child was killed and Wait blocked).
func TestChildContextEndStopsTheWholeProcessGroup(t *testing.T) {
	dir := t.TempDir()
	pids := filepath.Join(dir, "pids")
	script := filepath.Join(dir, "pb")
	body := "#!/bin/sh\nsleep 300 &\necho $$ $! > " + pids + "\nwait\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	platform := &unixPlatform{executable: script, stdout: io.Discard, stderr: io.Discard,
		account: func(statedir.Install) (childAccount, error) {
			return childAccount{Name: "self", UID: uint32(os.Geteuid()), GID: uint32(os.Getegid()), Home: dir}, nil
		}}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); <-time.After(20 * time.Millisecond) {
			if data, err := os.ReadFile(pids); err == nil && len(strings.Fields(string(data))) == 2 {
				break
			}
		}
		cancel()
	}()
	started := time.Now()
	if _, err := platform.RunUserDir(ctx, statedir.Install{LoginUser: "self"}, "ensure", nil); err == nil {
		t.Fatal("a cancelled child reported success")
	}
	if elapsed := time.Since(started); elapsed > childWaitDelay+5*time.Second {
		t.Fatalf("RunUserDir took %s after its context ended", elapsed)
	}
	data, err := os.ReadFile(pids)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range strings.Fields(string(data)) {
		pid, _ := strconv.Atoi(field)
		for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; <-time.After(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				_ = syscall.Kill(pid, syscall.SIGKILL)
				t.Fatalf("process %d outlived its cancelled parent", pid)
			}
		}
	}
}

// Every child copies its output into paperboatd's sinks from its own goroutine; two at once must not race on a
// shared writer (run with -race: before, the host and sessions children wrote one buffer concurrently).
func TestChildrenShareTheOutputSinksSafely(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "pb")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ni=0\nwhile [ $i -lt 200 ]; do echo line $i >&2; i=$((i+1)); done\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	var shared strings.Builder
	platform := newUnixPlatform(script, false, false, &shared, &shared)
	record := statedir.Install{LoginUser: "self", Home: dir}
	done := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := platform.RunUserDir(context.Background(), record, "ensure", nil)
			done <- err
		}()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if lines := strings.Count(shared.String(), "\n"); lines != 400 {
		t.Fatalf("%d lines reached the shared sink, want 400", lines)
	}
}
