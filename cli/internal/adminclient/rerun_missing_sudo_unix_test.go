//go:build !windows

package adminclient

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// Where sudo is not installed, the re-run is a refusal that says so and how to run the exact command
// as root, with the missing sudo as its typed cause: never a path error or a sudo command.
func TestPurgeWithoutSudoNamesTheMissingSudo(t *testing.T) {
	withSudo(t, false)
	executable := filepath.Join(t.TempDir(), "pb")
	e := Escalator{
		Interactive: func() bool { return true },
		Executable:  func() (string, error) { return executable, nil },
		Args:        []string{"uninstall", "--yes"},
		Rerun:       rerunElevated,
		Stderr:      io.Discard,
	}
	err := e.escalate(t.Context(), &adminapi.RoleError{Need: adminapi.RoleAdmin})
	var refusal *Refusal
	var pathErr *fs.PathError
	if !errors.As(err, &refusal) || !errors.Is(err, exec.ErrNotFound) || errors.As(err, &pathErr) {
		t.Fatalf("want a refusal caused by the missing sudo, got %#v", err)
	}
	command := executable + " uninstall --yes"
	want := "This needs an administrator, and sudo is not installed on this computer. Run it as root: su -c '" + command +
		"', or log in as root and run " + command + "."
	if refusal.Message != want {
		t.Fatalf("message %q, want %q", refusal.Message, want)
	}
}

// Not at a terminal (a script, CI, a container exec) without sudo: the refusal must not print `sudo -- …`, a
// command that cannot run there. It says sudo is not installed and gives the su -c form, the missing sudo its
// typed cause, and nothing is re-run.
func TestNonInteractiveRefusalWithoutSudoGivesTheRootCommand(t *testing.T) {
	withSudo(t, false)
	executable := filepath.Join(t.TempDir(), "pb")
	reran := false
	e := Escalator{
		Interactive: func() bool { return false },
		Executable:  func() (string, error) { return executable, nil },
		Args:        []string{"uninstall", "--yes"},
		Rerun:       func(context.Context, string, []string) (int, error) { reran = true; return 0, nil },
	}
	roleErr := &adminapi.RoleError{Need: adminapi.RoleAdmin}
	err := e.escalate(t.Context(), roleErr)
	var refusal *Refusal
	if !errors.As(err, &refusal) || !errors.Is(err, exec.ErrNotFound) || !errors.Is(err, roleErr) || reran {
		t.Fatalf("want a refusal caused by the role and the missing sudo, no re-run; got %#v (reran %v)", err, reran)
	}
	command := executable + " uninstall --yes"
	want := "This needs an administrator, and sudo is not installed on this computer. Run it as root: su -c '" + command +
		"', or log in as root and run " + command + "."
	if refusal.Message != want {
		t.Fatalf("message %q, want %q", refusal.Message, want)
	}
}
