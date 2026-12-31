//go:build windows

package process

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
)

type refusingSessions struct {
	sessions
	refused string
}

func (s *refusingSessions) Create(ctx context.Context, request session.CreateRequest) (session.Snapshot, error) {
	snapshot, _ := s.sessions.Create(ctx, request)
	if request.Command.Path == s.refused {
		return session.Snapshot{}, errors.New("it does not start")
	}
	return snapshot, nil
}

// The Store's PowerShell 7 comes before Windows PowerShell, which a terminal gets when the other does not start. A shell
// that is not Windows PowerShell is never replaced.
func TestATerminalPrefersTheStorePowerShell(t *testing.T) {
	folder := t.TempDir()
	builtin, other, store := filepath.Join(folder, "powershell.exe"), filepath.Join(folder, "cmd.exe"), filepath.Join(folder, "store", "pwsh.exe")
	for _, path := range []string{builtin, other} {
		if err := os.WriteFile(path, nil, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	before := storePowerShell
	t.Cleanup(func() { storePowerShell = before })
	for _, test := range []struct {
		shell, store, refused string
		want                  []string
	}{
		{builtin, store, "", []string{store}},
		{builtin, store, store, []string{store, builtin}},
		{builtin, "", "", []string{builtin}},
		{other, store, "", []string{other}},
	} {
		storePowerShell = func() string { return test.store }
		runtime := &refusingSessions{refused: test.refused}
		launcher, err := NewShellLauncher(test.shell, []string{"SHELL=" + test.shell}, runtime)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := launcher.Launch(t.Context(), LaunchRequest{ID: "terminal"}); err != nil {
			t.Fatal(err)
		}
		if len(runtime.created) != len(test.want) {
			t.Fatalf("%+v: %d starts", test, len(runtime.created))
		}
		for i, want := range test.want {
			command := runtime.created[i].Command
			if !sameFile(command.Path, want) || !sameFile(environmentValue(command.Env, "SHELL"), want) {
				t.Fatalf("%+v: start %d is %s with SHELL=%s", test, i, command.Path, environmentValue(command.Env, "SHELL"))
			}
		}
	}
}

// sameFile compares names: a runner's temporary folder has a short one that the launcher resolves.
func sameFile(a, b string) bool { return filepath.Base(a) == filepath.Base(b) }
