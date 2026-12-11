//go:build !windows

package systemenv

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const covR2SysEnvLogEnv = "COVR2SYSENV_TOOL_LOG"

// covR2SysEnvWriteTool installs a fake executable named name on PATH whose script appends its
// arguments (one line) to a log file, then runs body. It returns the log path.
func covR2SysEnvWriteTool(t *testing.T, name, body string) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$" + covR2SysEnvLogEnv + "\"\n" + body
	if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "invoked.log")
	t.Setenv(covR2SysEnvLogEnv, logPath)
	if orig := os.Getenv("PATH"); orig != "" {
		t.Setenv("PATH", dir+string(os.PathListSeparator)+orig)
	} else {
		t.Setenv("PATH", dir)
	}
	return logPath
}

func covR2SysEnvAssertNotInvoked(t *testing.T, logPath string) {
	t.Helper()
	if _, err := os.Lstat(logPath); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("fake tool ran (log stat err %v), want it never invoked", err)
	}
}

// run: a spent budget never starts the command, a failing command's error carries its trimmed
// stderr but never the arguments past the second (they are values), and commandCap kills a slow
// command with errManagerSlow.
func TestCovR2SysEnvManagerRunBudgetSecretsTimeout(t *testing.T) {
	const secret = "covr2-secret-value"

	t.Run("success runs the command with its arguments", func(t *testing.T) {
		logPath := covR2SysEnvWriteTool(t, "covr2sysenv-tool", "")
		if err := run(context.Background(), "covr2sysenv-tool", "setenv", "API_KEY", secret); err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(read(t, logPath)); got != "setenv API_KEY "+secret {
			t.Fatalf("invoked with %q", got)
		}
	})

	t.Run("spent budget does not start the command", func(t *testing.T) {
		logPath := covR2SysEnvWriteTool(t, "covr2sysenv-tool", "")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := run(ctx, "covr2sysenv-tool", "setenv", "API_KEY", secret)
		if !errors.Is(err, errManagerSlow) {
			t.Fatalf("run with a spent budget: %v, want errManagerSlow", err)
		}
		if !strings.Contains(err.Error(), "covr2sysenv-tool") || !strings.Contains(err.Error(), "setenv") {
			t.Fatalf("error %q does not name the command", err)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaks the secret value: %q", err)
		}
		covR2SysEnvAssertNotInvoked(t, logPath)
	})

	t.Run("failing command reports stderr but no argument values", func(t *testing.T) {
		logPath := covR2SysEnvWriteTool(t, "covr2sysenv-tool", "printf 'covr2sysenv-boom\\n' >&2\nexit 3\n")
		err := run(context.Background(), "covr2sysenv-tool", "setenv", "API_KEY", secret)
		if err == nil {
			t.Fatal("a failing command returned nil")
		}
		if errors.Is(err, errManagerSlow) {
			t.Fatalf("a fast failure ended as errManagerSlow: %v", err)
		}
		if !strings.Contains(err.Error(), "covr2sysenv-boom") {
			t.Fatalf("error %q lacks the command's stderr", err)
		}
		if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "API_KEY") {
			t.Fatalf("error leaks command arguments past the second: %q", err)
		}
		if got := strings.TrimSpace(read(t, logPath)); got != "setenv API_KEY "+secret {
			t.Fatalf("invoked with %q", got)
		}
	})

	t.Run("commandCap stops a slow command as errManagerSlow", func(t *testing.T) {
		oldCap := commandCap
		commandCap = 500 * time.Millisecond
		t.Cleanup(func() { commandCap = oldCap })
		logPath := covR2SysEnvWriteTool(t, "covr2sysenv-tool", "exec sleep 3\n")
		start := time.Now()
		err := run(context.Background(), "covr2sysenv-tool", "setenv", "API_KEY", secret)
		if took := time.Since(start); took >= 2*time.Second {
			t.Fatalf("run took %s past a %s cap", took, commandCap)
		}
		if !errors.Is(err, errManagerSlow) {
			t.Fatalf("a capped command: %v, want errManagerSlow", err)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaks the secret value: %q", err)
		}
		if got := strings.TrimSpace(read(t, logPath)); got != "setenv API_KEY "+secret {
			t.Fatalf("invoked with %q", got)
		}
	})
}

// systemdManager.Unset: no names means no invocation (even on a spent budget), names go to
// systemctl unset-environment in the caller's order, and a failure reports systemctl and stderr
// without the names.
func TestCovR2SysEnvSystemdManagerUnsetRunsSystemctlUnsetEnvironment(t *testing.T) {
	t.Run("no names never invokes systemctl", func(t *testing.T) {
		logPath := covR2SysEnvWriteTool(t, "systemctl", "")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := (systemdManager{}).Unset(ctx, nil); err != nil {
			t.Fatalf("unset with no names on a spent budget: %v", err)
		}
		covR2SysEnvAssertNotInvoked(t, logPath)
	})

	t.Run("names pass to unset-environment in order", func(t *testing.T) {
		logPath := covR2SysEnvWriteTool(t, "systemctl", "")
		if err := (systemdManager{}).Unset(context.Background(), []string{"ZETA", "ALPHA"}); err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(read(t, logPath)); got != "unset-environment ZETA ALPHA" {
			t.Fatalf("systemctl invoked with %q", got)
		}
	})

	t.Run("a refusal names systemctl and stderr, never the names", func(t *testing.T) {
		covR2SysEnvWriteTool(t, "systemctl", "printf 'covr2sysenv-systemctl-boom\\n' >&2\nexit 3\n")
		err := (systemdManager{}).Unset(context.Background(), []string{"COVR2SECRETNAME", "OTHERNAME"})
		if err == nil {
			t.Fatal("a refusing systemctl returned nil")
		}
		if errors.Is(err, errManagerSlow) {
			t.Fatalf("a fast refusal ended as errManagerSlow: %v", err)
		}
		if !strings.Contains(err.Error(), "systemctl unset-environment") {
			t.Fatalf("error %q does not name systemctl unset-environment", err)
		}
		if !strings.Contains(err.Error(), "covr2sysenv-systemctl-boom") {
			t.Fatalf("error %q lacks the command's stderr", err)
		}
		if strings.Contains(err.Error(), "COVR2SECRETNAME") || strings.Contains(err.Error(), "OTHERNAME") {
			t.Fatalf("error leaks the unset names: %q", err)
		}
	})

	t.Run("spent budget never invokes systemctl", func(t *testing.T) {
		logPath := covR2SysEnvWriteTool(t, "systemctl", "")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := (systemdManager{}).Unset(ctx, []string{"ALPHA"})
		if !errors.Is(err, errManagerSlow) {
			t.Fatalf("unset on a spent budget: %v, want errManagerSlow", err)
		}
		if !strings.Contains(err.Error(), "systemctl unset-environment") {
			t.Fatalf("error %q does not name systemctl unset-environment", err)
		}
		covR2SysEnvAssertNotInvoked(t, logPath)
	})
}
