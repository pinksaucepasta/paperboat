package service

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// startShellUnit starts script as a StopGroup detached unit (sh stays the group leader) and returns the controller
// and the pid of the background child the script records.
func startShellUnit(t *testing.T, script string) (DetachedController, int) {
	return startShellUnitAfter(t, "", script)
}

// startShellUnitAfter runs before ahead of starting the child (a trap there is inherited by it).
func startShellUnitAfter(t *testing.T, before, script string) (DetachedController, int) {
	t.Helper()
	directory := t.TempDir()
	childFile := filepath.Join(directory, "child.pid")
	shell, err := filepath.EvalSymlinks("/bin/sh") // the unit must name a regular file; /bin/sh is often a link
	if err != nil {
		t.Fatal(err)
	}
	definition := filepath.Join(directory, "paperboatd.service")
	body := "[Service]\nExecStart=" + quotedSystemdWord(shell) + " " + quotedSystemdWord("-c") + " " +
		quotedSystemdWord(before+"sleep 300 & echo $! > "+childFile+"; "+script) + "\n"
	if err := os.WriteFile(definition, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	controller := DetachedController{Definition: definition, StopGroup: true}
	if err := controller.Start(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	var child int
	for deadline := time.Now().Add(5 * time.Second); child == 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if value, err := os.ReadFile(childFile); err == nil {
			child, _ = strconv.Atoi(strings.TrimSpace(string(value)))
		}
	}
	if child == 0 {
		t.Fatal("the unit's child did not start")
	}
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	return controller, child
}

func waitGone(t *testing.T, pid int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if !processLive(pid) {
			return
		}
	}
	t.Fatalf("process %d still running after Remove", pid)
}

// A leader that defers SIGTERM in `wait` is stopped with its group at once, not after the 30 s stop limit.
func TestDetachedControllerStopGroupEndsTheGroupPromptly(t *testing.T) {
	controller, child := startShellUnit(t, "wait")
	started := time.Now()
	if err := controller.Remove(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("Remove took %s, want under 5s", took)
	}
	waitGone(t, child)
}

// A leader that already exited (a zombie this process never reaped) still has its group's live child stopped.
func TestDetachedControllerStopGroupEndsTheChildOfAZombieLeader(t *testing.T) {
	controller, child := startShellUnit(t, "sleep 1")
	leader := recordedPID(controller.Definition)
	for deadline := time.Now().Add(5 * time.Second); processLive(leader) && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
	}
	if processLive(leader) || detachedPID(controller.Definition) != 0 {
		t.Fatal("the leader did not become an unreaped zombie")
	}
	if err := controller.Remove(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	waitGone(t, child)
}

// Only a process leading its own group, never this process or its group, may have its group signalled.
func TestDetachedLeadsOwnGroupRefusesNonLeaders(t *testing.T) {
	if leadsOwnGroup(os.Getpid()) || leadsOwnGroup(syscall.Getpgrp()) {
		t.Fatal("this process's own group counted as a stoppable group")
	}
	command := exec.Command("sleep", "300") // inherits this process's group: not a leader
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = command.Process.Kill(); _ = command.Wait() }()
	if leadsOwnGroup(command.Process.Pid) {
		t.Fatal("a child in this process's group counted as a group leader")
	}
	leader := exec.Command("sleep", "300")
	leader.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := leader.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = leader.Process.Kill(); _ = leader.Wait() }()
	if !leadsOwnGroup(leader.Process.Pid) {
		t.Fatal("a process leading its own group was refused")
	}
}

// A group member that ignores SIGTERM is killed when the group stop limit runs out.
func TestDetachedControllerStopGroupKillsAMemberIgnoringTerm(t *testing.T) {
	limit := detachedGroupStopLimit
	detachedGroupStopLimit = 300 * time.Millisecond
	t.Cleanup(func() { detachedGroupStopLimit = limit })
	controller, child := startShellUnitAfter(t, "trap '' TERM; ", "sleep 1")
	for leader := recordedPID(controller.Definition); processLive(leader); time.Sleep(20 * time.Millisecond) {
	}
	if err := controller.Remove(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	waitGone(t, child)
}
