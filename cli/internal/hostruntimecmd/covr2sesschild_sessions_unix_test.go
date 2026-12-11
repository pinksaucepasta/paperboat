//go:build linux || darwin

package hostruntimecmd

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// covR2SessChildProc is a started child whose exit is reaped by a goroutine, so
// stopSessionsProcess's Kill(pid, 0) polling sees ESRCH instead of a zombie.
type covR2SessChildProc struct {
	pid    int
	done   chan error
	reaped bool
}

func covR2SessChildStart(t *testing.T, name string, args ...string) *covR2SessChildProc {
	t.Helper()
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting %s %v: %v", name, args, err)
	}
	proc := &covR2SessChildProc{pid: cmd.Process.Pid, done: make(chan error, 1)}
	go func() { proc.done <- cmd.Wait() }()
	t.Cleanup(func() { proc.covR2SessChildKill(t) })
	return proc
}

func covR2SessChildStartSleep(t *testing.T) *covR2SessChildProc {
	t.Helper()
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skipf("sleep not available: %v", err)
	}
	return covR2SessChildStart(t, "sleep", "300")
}

func (p *covR2SessChildProc) covR2SessChildWaitErr(t *testing.T) error {
	t.Helper()
	if p.reaped {
		t.Fatal("covR2SessChildProc reaped twice")
	}
	select {
	case err := <-p.done:
		p.reaped = true
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("process %d still running after 5s", p.pid)
		return nil
	}
}

func (p *covR2SessChildProc) covR2SessChildAssertAlive(t *testing.T) {
	t.Helper()
	if err := syscall.Kill(p.pid, 0); err != nil {
		t.Fatalf("process %d should still be alive: %v", p.pid, err)
	}
	select {
	case err := <-p.done:
		p.reaped = true
		t.Fatalf("process %d exited (%v) when it should still be running", p.pid, err)
	default:
	}
}

func (p *covR2SessChildProc) covR2SessChildKill(t *testing.T) {
	t.Helper()
	if p.reaped {
		return
	}
	if err := syscall.Kill(p.pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		t.Errorf("killing leftover process %d: %v", p.pid, err)
		return
	}
	select {
	case <-p.done:
		p.reaped = true
	case <-time.After(5 * time.Second):
		t.Errorf("process %d still running 5s after SIGKILL", p.pid)
	}
}

// StopSessionsChildren must end every live owner's process, and leave a pid
// file whose owner holds no lock (a dead owner) alone.
func TestCovR2SessChildStopSessionsChildrenEndsEveryLiveOwner(t *testing.T) {
	t.Run("no owners", func(t *testing.T) {
		t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := StopSessionsChildren(ctx); err != nil {
			t.Fatalf("with no owners: %v, want nil", err)
		}
	})

	t.Run("ends every live owner and leaves unlocked pidfiles alone", func(t *testing.T) {
		t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
		first := covR2SessChildStartSleep(t)
		second := covR2SessChildStartSleep(t)
		bystander := covR2SessChildStartSleep(t)

		for _, owner := range []struct {
			generation string
			proc       *covR2SessChildProc
		}{
			{strings.Repeat("1", 32), first},
			{strings.Repeat("2", 32), second},
		} {
			release, err := sessionowner.LockSessions(owner.generation)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := release(); err != nil {
					t.Errorf("releasing %s lock: %v", owner.generation, err)
				}
			})
			pidPath := filepath.Join(sessionowner.SessionsRunDir(), owner.generation+".pid")
			if err := os.WriteFile(pidPath, []byte(strconv.Itoa(owner.proc.pid)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// A pid file with no lock behind it belongs to an owner that already
		// ended; --stop must not signal the process it names.
		deadPath := filepath.Join(sessionowner.SessionsRunDir(), strings.Repeat("3", 32)+".pid")
		if err := os.WriteFile(deadPath, []byte(strconv.Itoa(bystander.pid)), 0o600); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := StopSessionsChildren(ctx); err != nil {
			t.Fatalf("stopping the owners: %v, want nil", err)
		}
		if err := first.covR2SessChildWaitErr(t); err == nil {
			t.Error("first owner exited cleanly, want death by SIGTERM")
		}
		if err := second.covR2SessChildWaitErr(t); err == nil {
			t.Error("second owner exited cleanly, want death by SIGTERM")
		}
		bystander.covR2SessChildAssertAlive(t)
	})
}

func TestCovR2SessChildStopSessionsProcessTermsLiveAndIgnoresDead(t *testing.T) {
	t.Run("live process is termed", func(t *testing.T) {
		proc := covR2SessChildStartSleep(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := stopSessionsProcess(ctx, proc.pid); err != nil {
			t.Fatalf("stopping a live process: %v, want nil", err)
		}
		if err := proc.covR2SessChildWaitErr(t); err == nil {
			t.Error("process exited cleanly, want death by SIGTERM")
		}
	})

	t.Run("reaped pid is ignored", func(t *testing.T) {
		proc := covR2SessChildStartSleep(t)
		if err := syscall.Kill(proc.pid, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		if err := proc.covR2SessChildWaitErr(t); err == nil {
			t.Fatal("SIGKILLed process exited cleanly")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := stopSessionsProcess(ctx, proc.pid); err != nil {
			t.Fatalf("stopping a reaped pid: %v, want nil (ESRCH)", err)
		}
	})

	t.Run("cancelled context leaves a TERM-ignoring process running", func(t *testing.T) {
		ready := filepath.Join(t.TempDir(), "ready")
		proc := covR2SessChildStart(t, "/bin/sh", "-c", `trap '' TERM; touch "$1"; while :; do sleep 1; done`, "sh", ready)
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, err := os.Stat(ready); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("TERM-trapping child never became ready")
			}
			time.Sleep(10 * time.Millisecond)
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := stopSessionsProcess(ctx, proc.pid)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("stopping with a cancelled context: %v, want context.Canceled", err)
		}
		proc.covR2SessChildAssertAlive(t)
	})
}
