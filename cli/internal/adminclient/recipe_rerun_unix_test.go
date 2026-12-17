//go:build !windows

package adminclient

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// G-35 (golden 2026-12-17, linux #1/#3, macos #3): `PB_RECIPE=pbr_… pb pair` over ssh as a user with passwordless sudo
// was refused with "Run: sudo -- pb pair", a command that loses PB_RECIPE to sudo's environment reset. A recipe
// pairing never prompts, so with passwordless sudo it re-runs itself through sudo keeping PB_RECIPE; any other
// operation, or sudo that would ask, still prints the command, which now keeps PB_RECIPE too.
func TestRecipeBindWithoutTerminalRerunsThroughPasswordlessSudo(t *testing.T) {
	dir := t.TempDir()
	argv := filepath.Join(dir, "argv")
	script := "#!/bin/sh\necho \"$@\" > '" + argv + "'\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("PB_RECIPE", "pbr_test")
	passwordless := true
	original := sudoNeedsNoPassword
	t.Cleanup(func() { sudoNeedsNoPassword = original })
	sudoNeedsNoPassword = func(context.Context) bool { return passwordless }
	executable := filepath.Join(t.TempDir(), "pb")
	if err := os.WriteFile(executable, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	escalator := func() Escalator {
		return Escalator{
			Call: func(context.Context, adminapi.Request) (adminapi.Response, error) {
				return adminapi.Response{}, &adminapi.RoleError{Need: adminapi.RoleAdmin}
			},
			Interactive: func() bool { return false },
			Executable:  func() (string, error) { return executable, nil },
			Args:        []string{"pair", "--json"},
			Rerun:       rerunElevated,
			Stderr:      &strings.Builder{},
		}
	}

	_, err := escalator().Do(t.Context(), adminapi.Request{Op: adminapi.OpRecipeBind})
	var exit RerunExit
	if !errors.As(err, &exit) || exit.Code != 0 {
		t.Fatalf("a recipe bind with passwordless sudo must re-run elevated, got %v", err)
	}
	ran, _ := os.ReadFile(argv)
	if got := strings.TrimSpace(string(ran)); !strings.HasPrefix(got, "--preserve-env=PB_RECIPE -- /") || !strings.HasSuffix(got, "/pb pair --json") {
		t.Fatalf("sudo ran %q, want --preserve-env=PB_RECIPE -- <absolute pb> pair --json", got)
	}

	var refusal *Refusal
	_, err = escalator().Do(t.Context(), adminapi.Request{Op: adminapi.OpUninstall})
	if !errors.As(err, &refusal) {
		t.Fatalf("any other operation without a terminal still prints the command, got %v", err)
	}
	passwordless = false
	_, err = escalator().Do(t.Context(), adminapi.Request{Op: adminapi.OpRecipeBind})
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "Run: sudo --preserve-env=PB_RECIPE -- ") {
		t.Fatalf("a recipe bind whose sudo would ask prints a command that keeps PB_RECIPE, got %v", err)
	}
}
