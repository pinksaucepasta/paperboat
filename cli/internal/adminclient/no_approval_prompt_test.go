package adminclient

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// Restored from main 15fc66e584 (hostruntimecmd/install_refusal_windows_test.go), now where every escalation goes:
// where no elevation prompt can appear (Windows over SSH with a terminal, a scheduled task) a command that needs an
// administrator is refused at once with the exact command to run from an administrator terminal, and never starts
// the re-run, which would wait up to an hour for an answer nobody can give.
func TestInstallWithoutAnApprovalPromptRefusesWithTheAuthoredMessage(t *testing.T) {
	attached, prompt := terminalAttached, promptAvailable
	t.Cleanup(func() { terminalAttached, promptAvailable = attached, prompt })
	terminalAttached, promptAvailable = func() bool { return true }, func() bool { return false }
	e := Default()
	e.Executable = func() (string, error) { return "/usr/local/bin/pb", nil }
	e.Rerun = func(context.Context, string, []string) (int, error) {
		t.Fatal("re-ran where no approval prompt can appear")
		return 0, nil
	}
	e.Stderr = io.Discard
	executable, err := filepath.Abs("/usr/local/bin/pb")
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"install"}, {"pair"}, {"uninstall"}, {"service", "start"}, {"set", "--user", "ana"}, {"doctor", "--repair"}} {
		e.Args = args
		err := e.escalate(t.Context(), &adminapi.RoleError{Need: adminapi.RoleAdmin})
		var refusal *Refusal
		if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "administrator") || !strings.Contains(refusal.Message, Command(runtime.GOOS, executable, args)) {
			t.Fatalf("%q: want the refusal naming the command, got %v", args, err)
		}
	}
	promptAvailable = func() bool { return true }
	if !Default().Interactive() {
		t.Fatal("a terminal that can show the prompt must re-run")
	}
}
