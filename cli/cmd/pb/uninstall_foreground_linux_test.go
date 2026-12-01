package main

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestIsForegroundDaemonMatchesOnlyPbDaemonForeground(t *testing.T) {
	for cmdline, want := range map[string]bool{
		"/home/u/.local/bin/pb\x00daemon\x00--foreground\x00":          true,
		"pb\x00daemon\x00--config\x00/x\x00--foreground\x00":           true,
		"pb\x00daemon\x00__runtime-hostd\x00":                          false,
		"pb\x00uninstall\x00--confirmation\x00UNINSTALL PAPERBOAT\x00": false,
		"/usr/bin/sleep\x00daemon\x00--foreground\x00":                 false,
	} {
		if got := isForegroundDaemon([]byte(cmdline)); got != want {
			t.Errorf("%q: %v, want %v", cmdline, got, want)
		}
	}
}

// Coordinator decision 12-01: a container whose PID 1 is pb's foreground daemon refuses uninstall, removing nothing.
func TestUninstallRefusesWhenPbIsTheContainersMainProcess(t *testing.T) {
	previous := listForegroundDaemons
	listForegroundDaemons = func() []foregroundDaemon { return []foregroundDaemon{{pid: 1, pgid: 1}} }
	t.Cleanup(func() { listForegroundDaemons = previous })
	if err := refuseForegroundDaemonAsPID1(); !errors.Is(err, errForegroundDaemonIsPID1) {
		t.Fatalf("err = %v", err)
	}
}

// golden G-07 --user container: a `pb daemon --foreground` started in a terminal kept running through uninstall with
// its hostd and session owner, and rewrote its state. Uninstall stops its whole process group.
func TestStopForegroundDaemonsEndsTheDaemonsProcessGroup(t *testing.T) {
	leader := exec.Command("/bin/sh", "-c", "sleep 300 & wait")
	leader.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := leader.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = leader.Wait(); close(done) }()
	t.Cleanup(func() { _ = syscall.Kill(-leader.Process.Pid, syscall.SIGKILL) })
	time.Sleep(200 * time.Millisecond) // the child sleep is in the group
	previous := listForegroundDaemons
	listForegroundDaemons = func() []foregroundDaemon {
		return []foregroundDaemon{{pid: leader.Process.Pid, pgid: leader.Process.Pid}}
	}
	t.Cleanup(func() { listForegroundDaemons = previous })
	if err := stopForegroundDaemons(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the foreground daemon kept running")
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if errors.Is(syscall.Kill(-leader.Process.Pid, 0), syscall.ESRCH) {
			return
		}
	}
	t.Fatal("a process of the daemon's group (hostd's stand-in) survived")
}
