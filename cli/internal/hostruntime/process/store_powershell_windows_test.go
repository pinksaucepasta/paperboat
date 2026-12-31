//go:build windows

package process

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
)

// A terminal that would get Windows PowerShell starts the Store's PowerShell 7, looked up at each start: a restart after
// the Store's update takes the new folder, and Windows PowerShell when there is none that starts. Other shells stay.
func TestATerminalPrefersTheStorePowerShell(t *testing.T) {
	root := t.TempDir()
	adapter, err := pty.NewShellAdapter(root)
	if err != nil {
		t.Fatal(err)
	}
	program := func(folder, name string) string {
		t.Helper()
		path := filepath.Join(root, folder, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, nil, 0o700)); err != nil {
			t.Fatal(err)
		}
		return path
	}
	builtin, other, first, second := program("system", "powershell.exe"), program("system", "cmd.exe"), program("7.7.1", "pwsh.exe"), program("7.7.2", "pwsh.exe")
	before := storePowerShell
	t.Cleanup(func() { storePowerShell = before })
	system := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	var started []string
	manager, err := session.NewManager(session.ManagerConfig{Launch: func(command pty.Command) (session.PTYProcess, error) {
		return StartTerminal(command, func(command pty.Command) (session.PTYProcess, error) {
			started = append(started, filepath.Base(filepath.Dir(command.Path)))
			if _, err := os.Stat(command.Path); err != nil {
				return nil, pty.ErrInvalidCommand // as the adapter says
			}
			if got := environmentValue(command.Env, "SHELL"); filepath.Base(got) != filepath.Base(command.Path) {
				t.Errorf("%s starts with SHELL=%s", command.Path, got)
			}
			command.Path, command.Args = system, []string{"/d", "/c", "exit"} // the programs here are empty files
			return adapter.Start(command)
		})
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Shutdown(context.Background())
	launch := func(id, shell string) {
		t.Helper()
		launcher, err := NewShellLauncher(shell, []string{"SHELL=" + shell, "SystemRoot=" + os.Getenv("SystemRoot")}, manager)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := launcher.Launch(t.Context(), LaunchRequest{ID: id, Name: id, CWD: root, Dimensions: pty.Dimensions{Columns: 80, Rows: 24}}); err != nil {
			t.Fatal(err)
		}
	}
	restart := func() {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			_, err := manager.Restart("terminal")
			if err == nil {
				return
			}
			if !errors.Is(err, session.ErrSessionRunning) || time.Now().After(deadline) {
				t.Fatal(err)
			}
		}
	}
	expect := func(want ...string) {
		t.Helper()
		if !slices.Equal(started, want) {
			t.Fatalf("started from %v, want %v", started, want)
		}
		started = nil
	}

	storePowerShell = func() string { return first }
	launch("terminal", builtin)
	expect("7.7.1")
	if err := os.RemoveAll(filepath.Dir(first)); err != nil {
		t.Fatal(err)
	}
	restart()
	expect("7.7.1", "system")
	storePowerShell = func() string { return second }
	restart()
	expect("7.7.2")
	storePowerShell = func() string { return "" }
	restart()
	expect("system")
	storePowerShell = func() string { return second }
	launch("other", other)
	expect("system")
}
