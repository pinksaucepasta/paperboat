//go:build darwin || linux

package localdaemon

import (
	"context"
	"syscall"
	"testing"
	"time"
)

// The operator restarts the system daemon by ending its own process and waiting for the next one.
func TestRestartOwnDaemonWaitsForANewProcess(t *testing.T) {
	pids, killed := []int{41, 41, 0, 52}, 0
	processID := func(context.Context) (int, error) {
		pid := pids[0]
		if len(pids) > 1 {
			pids = pids[1:]
		}
		return pid, nil
	}
	if err := restartOwnDaemon(context.Background(), processID, func(pid int) error { killed = pid; return nil }, time.Millisecond); err != nil || killed != 41 || pids[0] != 52 {
		t.Fatalf("killed %d, left %v: %v", killed, pids, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	stuck := func(context.Context) (int, error) { return 41, nil }
	if err := restartOwnDaemon(ctx, stuck, func(int) error { return nil }, time.Millisecond); err == nil {
		t.Fatal("a daemon that never restarted was reported restarted")
	}
	if err := restartOwnDaemon(context.Background(), stuck, func(int) error { return syscall.EPERM }, time.Millisecond); err == nil {
		t.Fatal("a refused signal was reported as a restart")
	}
}

func TestLaunchdProcessID(t *testing.T) {
	output := "system/dev.paperboat.paperboatd = {\n\tactive count = 1\n\tstate = running\n\tpid = 731\n\tendpoints = {\n\t\tpid = 9\n\t}\n}\n"
	if pid := launchdProcessID(output); pid != 731 {
		t.Fatalf("pid = %d", pid)
	}
	if pid := launchdProcessID("system/x = {\n\tstate = waiting\n}\n"); pid != 0 {
		t.Fatalf("stopped job pid = %d", pid)
	}
}
