//go:build !windows

package adminclient

import (
	"errors"
	"io"
	"io/fs"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// golden G-07: a machine without sudo named "/usr/bin/sudo" as a file uninstall could not remove. The re-run under
// sudo that is not installed is a refusal naming sudo and the exact command an administrator runs, with the missing
// sudo as its typed cause, never a path error.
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
	if message := refusal.Message; !strings.Contains(message, "needs an administrator") || !strings.Contains(message, "sudo -- ") ||
		!strings.HasSuffix(message, "pb uninstall --yes") || strings.Contains(message, "Could not remove") {
		t.Fatalf("message %q must name sudo and the exact command", message)
	}
}
