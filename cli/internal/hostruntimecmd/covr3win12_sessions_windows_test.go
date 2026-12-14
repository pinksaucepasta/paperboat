//go:build windows

package hostruntimecmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// covR3win12Proc is a started ping whose exit is reaped by a goroutine, so
// assertions see the process state through the wait result.
type covR3win12Proc struct {
	cmd    *exec.Cmd
	pid    int
	done   chan error
	reaped bool
}

func covR3win12StartPing(t *testing.T) *covR3win12Proc {
	t.Helper()
	ping, err := exec.LookPath("ping")
	if err != nil {
		t.Skipf("ping not available: %v", err)
	}
	cmd := exec.Command(ping, "-n", "120", "127.0.0.1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting ping: %v", err)
	}
	proc := &covR3win12Proc{cmd: cmd, pid: cmd.Process.Pid, done: make(chan error, 1)}
	go func() { proc.done <- cmd.Wait() }()
	t.Cleanup(func() { proc.covR3win12Kill(t) })
	return proc
}

func (p *covR3win12Proc) covR3win12WaitErr(t *testing.T) error {
	t.Helper()
	if p.reaped {
		t.Fatal("covR3win12Proc reaped twice")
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

func (p *covR3win12Proc) covR3win12AssertAlive(t *testing.T) {
	t.Helper()
	if p.reaped {
		t.Fatal("covR3win12Proc reaped twice")
	}
	select {
	case err := <-p.done:
		p.reaped = true
		t.Fatalf("process %d exited (%v) when it should still be running", p.pid, err)
	default:
	}
}

func (p *covR3win12Proc) covR3win12Kill(t *testing.T) {
	t.Helper()
	if p.reaped {
		return
	}
	if err := p.cmd.Process.Kill(); err != nil {
		t.Errorf("killing leftover process %d: %v", p.pid, err)
		return
	}
	select {
	case <-p.done:
		p.reaped = true
	case <-time.After(5 * time.Second):
		t.Errorf("process %d still running 5s after Kill", p.pid)
	}
}

func TestCovR3Win12CurrentSessionsAccount(t *testing.T) {
	wantSID, err := currentWindowsSID()
	if err != nil || wantSID == "" {
		t.Skipf("requires the current user token: %v", err)
	}

	t.Run("happy path", func(t *testing.T) {
		account, err := currentSessionsAccount()
		if err != nil {
			t.Fatal(err)
		}
		if account.sid != wantSID {
			t.Fatalf("sid = %q, want the current token SID %q", account.sid, wantSID)
		}
		parsed, err := windows.StringToSid(account.sid)
		if err != nil || parsed == nil || !parsed.IsValid() || parsed.String() != account.sid {
			t.Fatalf("sid %q is not a canonical valid SID: %v", account.sid, err)
		}

		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		if !filepath.IsAbs(account.home) || account.home != filepath.Clean(home) {
			t.Fatalf("home = %q, want the clean absolute profile directory %q", account.home, filepath.Clean(home))
		}

		system, err := windows.GetSystemDirectory()
		if err != nil {
			t.Fatal(err)
		}
		wantShell := filepath.Join(system, "cmd.exe")
		if account.shell != wantShell {
			t.Fatalf("shell = %q, want %q", account.shell, wantShell)
		}
		info, err := os.Stat(account.shell)
		if err != nil || !info.Mode().IsRegular() {
			t.Fatalf("shell %q: info = %v, err = %v, want an existing regular file", account.shell, info, err)
		}

		if account.uid != 0 || account.gid != 0 {
			t.Fatalf("uid/gid = %d/%d, want 0/0", account.uid, account.gid)
		}
	})

	t.Run("relative profile is refused", func(t *testing.T) {
		t.Setenv("USERPROFILE", `relative\path`)
		home, err := os.UserHomeDir()
		if err != nil || filepath.IsAbs(home) {
			t.Fatalf("fixture profile directory = %q err = %v, want a relative path", home, err)
		}

		account, err := currentSessionsAccount()
		if err == nil || !strings.Contains(err.Error(), "the login user's profile directory is unavailable") {
			t.Fatalf("relative profile: err = %v, want the profile-directory refusal", err)
		}
		if account != (sessionsAccount{}) {
			t.Fatalf("relative profile: account = %+v, want the zero account", account)
		}
	})
}

func TestCovR3Win12StopSessionsProcess(t *testing.T) {
	t.Run("live ping is killed", func(t *testing.T) {
		proc := covR3win12StartPing(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := stopSessionsProcess(ctx, proc.pid); err != nil {
			t.Fatalf("stopping a live process: %v, want nil", err)
		}
		if err := proc.covR3win12WaitErr(t); err == nil {
			t.Error("ping exited cleanly, want death by TerminateProcess")
		}
	})

	t.Run("reaped pid is ignored", func(t *testing.T) {
		proc := covR3win12StartPing(t)
		// A handle someone else still holds keeps the exited process openable, as it was in the CI failure.
		held, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(proc.pid))
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(held)
		if err := proc.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		if err := proc.covR3win12WaitErr(t); err == nil {
			t.Fatal("killed ping exited cleanly")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := stopSessionsProcess(ctx, proc.pid); err != nil {
			t.Fatalf("stopping a reaped pid: %v, want nil", err)
		}
	})

	t.Run("bystander is left running", func(t *testing.T) {
		victim := covR3win12StartPing(t)
		bystander := covR3win12StartPing(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := stopSessionsProcess(ctx, victim.pid); err != nil {
			t.Fatalf("stopping the victim: %v, want nil", err)
		}
		if err := victim.covR3win12WaitErr(t); err == nil {
			t.Error("victim exited cleanly, want death by TerminateProcess")
		}
		bystander.covR3win12AssertAlive(t)
	})
}
