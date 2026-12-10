//go:build !windows

package adminclient

import (
	"errors"
	"io"
	"io/fs"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// golden G-07: a machine without sudo named "/usr/bin/sudo" as a file uninstall could not remove. The re-run under
// sudo that is not installed is a refusal saying sudo is not installed and how to run the exact command as root,
// with the missing sudo as its typed cause, never a path error and never a sudo command that cannot run.
func TestPurgeWithoutSudoNamesTheMissingSudo(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no sudo anywhere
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
