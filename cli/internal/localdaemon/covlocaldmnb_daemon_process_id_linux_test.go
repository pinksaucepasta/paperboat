//go:build linux

package localdaemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// covLocalDmnBFakeSystemctl puts a fake systemctl first on PATH. It records its arguments in the
// returned file, runs outputCommand, and exits with exitCode. The real systemctl is never invoked:
// ExecRunner resolves the tool name through PATH (processlaunch.SystemTool is the identity off
// Windows), and service.ExecRunner{} inherits the test's environment.
func covLocalDmnBFakeSystemctl(t *testing.T, outputCommand string, exitCode int) string {
	t.Helper()
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" > \"$COVLOCALDMNB_ARGS\"\n" +
		outputCommand + "\n" +
		"exit " + strconv.Itoa(exitCode) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("COVLOCALDMNB_ARGS", argsFile)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argsFile
}

func TestCovLocalDmnBDaemonProcessIDLinux(t *testing.T) {
	t.Run("parses MainPID surrounded by whitespace", func(t *testing.T) {
		argsFile := covLocalDmnBFakeSystemctl(t, `printf ' 4242\n'`, 0)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		pid, err := daemonProcessID(ctx)
		if err != nil {
			t.Fatalf("daemonProcessID: %v", err)
		}
		if pid != 4242 {
			t.Fatalf("pid = %d, want 4242", pid)
		}
		args, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatal(err)
		}
		if want := "show\n--property=MainPID\n--value\npaperboatd.service\n"; string(args) != want {
			t.Fatalf("systemctl arguments = %q, want %q", args, want)
		}
	})

	t.Run("systemctl failure is propagated", func(t *testing.T) {
		covLocalDmnBFakeSystemctl(t, `printf 'boom\n'`, 1)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		pid, err := daemonProcessID(ctx)
		if pid != 0 {
			t.Fatalf("pid = %d, want 0 on systemctl failure", pid)
		}
		var commandErr *service.CommandError
		if !errors.As(err, &commandErr) {
			t.Fatalf("error = %v (%T), want a *service.CommandError from systemctl", err, err)
		}
		if commandErr.Tool != "systemctl" || commandErr.ExitCode() != 1 {
			t.Fatalf("command error = tool %q exit %d, want systemctl exit 1", commandErr.Tool, commandErr.ExitCode())
		}
	})

	t.Run("garbage MainPID is an error, not zero", func(t *testing.T) {
		covLocalDmnBFakeSystemctl(t, `printf 'not-a-pid\n'`, 0)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		pid, err := daemonProcessID(ctx)
		if pid != 0 {
			t.Fatalf("pid = %d, want 0 on garbage MainPID", pid)
		}
		var numErr *strconv.NumError
		if !errors.As(err, &numErr) {
			t.Fatalf("error = %v (%T), want a *strconv.NumError from Atoi", err, err)
		}
	})

	t.Run("empty MainPID is an error, not zero", func(t *testing.T) {
		covLocalDmnBFakeSystemctl(t, ``, 0)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		pid, err := daemonProcessID(ctx)
		if pid != 0 {
			t.Fatalf("pid = %d, want 0 on empty MainPID", pid)
		}
		var numErr *strconv.NumError
		if !errors.As(err, &numErr) {
			t.Fatalf("error = %v (%T), want a *strconv.NumError from Atoi", err, err)
		}
	})

	t.Run("zero MainPID means no process and no error", func(t *testing.T) {
		argsFile := covLocalDmnBFakeSystemctl(t, `printf '0\n'`, 0)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		pid, err := daemonProcessID(ctx)
		if err != nil {
			t.Fatalf("daemonProcessID: %v", err)
		}
		if pid != 0 {
			t.Fatalf("pid = %d, want 0", pid)
		}
		if _, err := os.Stat(argsFile); err != nil {
			t.Fatalf("fake systemctl was not invoked: %v", err)
		}
	})
}
