package managedssh

import (
	"errors"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// Once the tool has ended its process id may be another process's: the watchdog is gone by then and signals nobody.
func TestWatchdogEndsWithTheToolAndSignalsNobody(t *testing.T) {
	other := exec.Command("/bin/sleep", "60") // stands for the process that got the id
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = other.Wait(); close(done) }()
	defer func() { _ = other.Process.Kill(); <-done }()
	started, release := bindChildToParent(other)
	started()
	before := time.Now()
	release()
	if took := time.Since(before); took > 900*time.Millisecond {
		t.Errorf("the watchdog ended after %s", took)
	}
	select {
	case <-done:
		t.Fatal("the watchdog signalled the process")
	case <-time.After(1500 * time.Millisecond):
	}
	if errors.Is(syscall.Kill(other.Process.Pid, 0), syscall.ESRCH) {
		t.Fatal("the process is gone")
	}
}
