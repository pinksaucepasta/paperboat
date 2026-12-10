//go:build !windows

package adminclient

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// A non-administrator's `pb uninstall` re-runs itself under sudo (paperboatd's OpUninstall is an administrator
// operation, and with paperboatd down RequireAdmin escalates the same way). A refused sudo reaches the person with
// sudo's own diagnostic and ends the command with sudo's failure: it is never taken for a finished removal.
func TestPurgeUnderARefusedSudoNamesSudo(t *testing.T) {
	dir := t.TempDir()
	argv := filepath.Join(dir, "argv")
	script := "#!/bin/sh\necho \"$@\" > '" + argv + "'\necho 'sudo: a password is required' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	executable := filepath.Join(t.TempDir(), "pb")
	if err := os.WriteFile(executable, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	terminal, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stderr
	os.Stderr = terminal
	t.Cleanup(func() { os.Stderr = previous; _ = terminal.Close() })
	var notice strings.Builder
	e := Escalator{
		Interactive: func() bool { return true },
		Executable:  func() (string, error) { return executable, nil },
		Args:        []string{"uninstall", "--yes"},
		Rerun:       rerunElevated,
		Stderr:      &notice,
	}
	err = e.escalate(t.Context(), &adminapi.RoleError{Need: adminapi.RoleAdmin})
	var exit RerunExit
	if !errors.As(err, &exit) || exit.Code != 1 {
		t.Fatalf("a refused sudo must end the command with sudo's exit code 1, got %v", err)
	}
	shown, _ := os.ReadFile(terminal.Name())
	if !strings.Contains(string(shown), "sudo: a password is required") || !strings.Contains(notice.String(), "needs an administrator") {
		t.Fatalf("the person must see why and sudo's refusal: notice %q, sudo %q", notice.String(), shown)
	}
	ran, _ := os.ReadFile(argv)
	if got := strings.TrimSpace(string(ran)); !strings.HasPrefix(got, "-- /") || !strings.HasSuffix(got, "/pb uninstall --yes") {
		t.Fatalf("sudo ran %q, want -- <absolute pb> uninstall --yes", got)
	}
}
