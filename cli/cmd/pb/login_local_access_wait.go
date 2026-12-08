package main

import (
	"context"
	"io"
	"os"
	"runtime"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// localAccessStartWait bounds the step: login no longer depends on the guard (a local-access-only failure does not
// fail the refresh), so this only covers a guard a few seconds old.
var localAccessStartWait = 3 * time.Second

// containerGuardStarting reports a root container whose foreground supervisor has not yet opened the machine
// guard's socket: the daemon's refresh would wait for it, so pb login says so first. A var so tests can set it.
var containerGuardStarting = func() bool {
	if runtime.GOOS != "linux" || os.Geteuid() != 0 || !hostruntimecmd.ForegroundRunning() {
		return false
	}
	_, err := os.Lstat(machineguard.DefaultSocket)
	return err != nil
}

// awaitContainerLocalAccess shows a live step while a container's local access starts, bounded by
// localAccessStartWait; human output only. It never fails: the refresh that follows reports any real problem.
func awaitContainerLocalAccess(ctx context.Context, w io.Writer, jsonOutput bool) {
	if !containerGuardStarting() {
		return
	}
	end := func(bool) {}
	if !jsonOutput {
		end = hostruntimecmd.StartWaitStep(w, "Waiting for local access to start...")
	}
	deadline := time.Now().Add(localAccessStartWait)
	for containerGuardStarting() && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			end(false)
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
	end(!containerGuardStarting())
}
