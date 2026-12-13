//go:build darwin || linux

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/envhook"
	"github.com/spf13/cobra"
)

func covR2EnvHookWriteFakePB(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pb"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func covR2EnvHookCanonical(t *testing.T, path string) string {
	t.Helper()
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

func covR2EnvHookStatusCommand(configPath string, out *bytes.Buffer) *cobra.Command {
	command := &cobra.Command{Use: "hook"}
	command.Flags().String("config", configPath, "")
	command.SetOut(out)
	return command
}

// envHookShell: an explicit argument wins (even over an invalid $SHELL), the
// basename of $SHELL is the default, and anything outside bash/zsh/fish is
// refused with the unix message rather than defaulting to some shell.
func TestCovR2EnvHookShellExplicitArgAndShellEnvDefault(t *testing.T) {
	t.Setenv("SHELL", "/usr/bin/tcsh")
	if got, err := envHookShell([]string{"zsh"}); err != nil || got != "zsh" {
		t.Fatalf("explicit arg with invalid $SHELL: got %q err %v, want zsh nil", got, err)
	}
	if got, err := envHookShell([]string{"fish"}); err != nil || got != "fish" {
		t.Fatalf("explicit fish: got %q err %v", got, err)
	}

	t.Setenv("SHELL", "/usr/bin/zsh")
	if got, err := envHookShell(nil); err != nil || got != "zsh" {
		t.Fatalf("no arg, SHELL=/usr/bin/zsh: got %q err %v, want zsh", got, err)
	}
	t.Setenv("SHELL", "bash")
	if got, err := envHookShell(nil); err != nil || got != "bash" {
		t.Fatalf("no arg, SHELL=bash: got %q err %v, want bash", got, err)
	}
	// filepath.Base semantics: a trailing slash still names the shell.
	t.Setenv("SHELL", "/bin/fish/")
	if got, err := envHookShell(nil); err != nil || got != "fish" {
		t.Fatalf("no arg, SHELL=/bin/fish/: got %q err %v, want fish", got, err)
	}

	const wantMsg = "name the shell: pb env hook bash, zsh or fish"
	for _, tc := range []struct {
		name  string
		args  []string
		shell string
	}{
		{"unknown explicit shell", []string{"tcsh"}, "/usr/bin/zsh"},
		{"powershell is not a unix shell here", []string{"powershell"}, "/usr/bin/zsh"},
		{"empty explicit shell", []string{""}, "/usr/bin/zsh"},
		{"empty SHELL", nil, ""},
		{"unknown SHELL", nil, "/usr/bin/tcsh"},
		{"root SHELL", nil, "/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SHELL", tc.shell)
			got, err := envHookShell(tc.args)
			if got != "" || err == nil || !errors.Is(err, errUsage) || err.Error() != wantMsg {
				t.Fatalf("args %q SHELL %q: got %q err %v, want \"\" with usage error %q", tc.args, tc.shell, got, err, wantMsg)
			}
		})
	}
}

// envHookExecutable: an absolute pb on PATH wins over this (versioned)
// process; a pb reachable only through "." must not be trusted (exec returns
// ErrDot, a non-nil error), and with no pb on PATH it falls back to
// os.Executable(), never the bare name "pb".
func TestCovR2EnvHookExecutablePrefersPATHThenFallsBackToSelf(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fakeDir := covR2EnvHookWriteFakePB(t)
	emptyDir := t.TempDir()

	t.Setenv("PATH", fakeDir)
	if got := envHookExecutable(); covR2EnvHookCanonical(t, got) != covR2EnvHookCanonical(t, filepath.Join(fakeDir, "pb")) {
		t.Fatalf("PATH pb: got %q, want %q (not the test binary %q)", got, filepath.Join(fakeDir, "pb"), exe)
	}

	// A pb in the current directory only ("PATH=.") is not chosen: shell
	// startup must never run whatever ./pb happens to be.
	t.Chdir(fakeDir)
	t.Setenv("PATH", ".")
	if got := envHookExecutable(); got != exe {
		t.Fatalf("PATH=. with ./pb present: got %q, want os.Executable() %q", got, exe)
	}

	t.Setenv("PATH", emptyDir)
	if got := envHookExecutable(); got != exe {
		t.Fatalf("no pb on PATH: got %q, want os.Executable() %q", got, exe)
	}
}

// environmentHookStatus has three user-facing branches: nothing installed,
// installed without a recorded account, and installed with a record (which
// also prints the recorded workspace and loadEnvironmentHook's summary; with
// no login here that summary is the quiet one). The machine-wide recipe line
// printed first comes from the swapped system env, not the host.
func TestCovR2EnvHookStatusAllThreeBranches(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	_ = machineEnvTestEnv(t) // swaps envHookSystemEnv to an empty temp root
	configPath := filepath.Join(home, ".config", "paperboat", "config.json")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	command := covR2EnvHookStatusCommand(configPath, &out)
	run := func() string {
		t.Helper()
		out.Reset()
		if err := environmentHookStatus(command); err != nil {
			t.Fatalf("status: %v (output %q)", err, out.String())
		}
		return out.String()
	}

	got := run()
	if !strings.Contains(got, "Machine-wide recipe ENV: not installed.") ||
		!strings.Contains(got, "Paperboat ENV hook: not installed. Run `pb env hook --install`.") ||
		strings.Contains(got, "no recorded account") || strings.Contains(got, "workspace personal") {
		t.Fatalf("empty home status:\n%s", got)
	}
	if strings.Index(got, "Machine-wide recipe ENV") > strings.Index(got, "Paperboat ENV hook:") {
		t.Fatalf("system line must be printed before the hook line:\n%s", got)
	}

	rc := envhook.RCFile(home, "bash")
	if _, err := writeEnvHookLine(rc, envHookLine("bash", filepath.Join(home, "pb")), true); err != nil {
		t.Fatal(err)
	}
	got = run()
	if !strings.Contains(got, "Paperboat ENV hook: in "+rc+" but no recorded account; run `pb env hook --install` again.\n") ||
		strings.Contains(got, "workspace personal") {
		t.Fatalf("installed without record:\n%s", got)
	}

	record, err := json.Marshal(envHookRecord{Schema: envHookSchema, ServerURL: "https://api.example.test", AccountID: "acct_1", WorkspaceID: "personal"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(configPath), "env-hook.json"), record, 0o600); err != nil {
		t.Fatal(err)
	}
	got = run()
	quietSummary := "Nothing loads: the logged-in Paperboat account is not the one recorded, or this machine belongs to another account."
	if !strings.Contains(got, "Paperboat ENV hook: in "+rc+", workspace personal. "+quietSummary+"\n") ||
		strings.Contains(got, "no recorded account") {
		t.Fatalf("installed with record (no login, so quiet summary):\n%s", got)
	}
}
