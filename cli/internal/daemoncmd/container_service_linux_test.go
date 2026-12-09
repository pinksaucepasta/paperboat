package daemoncmd

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
)

func withNoSystemd(t *testing.T, value bool) {
	t.Helper()
	original := hostruntimecmd.NoSystemd
	t.Cleanup(func() { hostruntimecmd.NoSystemd = original })
	hostruntimecmd.NoSystemd = func() bool { return value }
}

// Without systemd pb service install would start a bare daemon and call it ready while the machine stays offline:
// it names pb daemon start and installs nothing.
func TestServiceInstallWithoutSystemdNamesDaemonStart(t *testing.T) {
	withNoSystemd(t, true)
	original := installDaemonService
	t.Cleanup(func() { installDaemonService = original })
	installed := false
	installDaemonService = func(context.Context, string, string, string) error { installed = true; return nil }
	cmd := serviceInstallCommand()
	cmd.SetArgs(nil)
	err := cmd.RunE(cmd, nil)
	if !errors.Is(err, errNoServiceWithoutSystemd) || !strings.Contains(err.Error(), "pb daemon start") || installed {
		t.Fatalf("err = %v, installed = %v", err, installed)
	}
}

// Without systemd pb service uninstall also stops the supervisor, or its lock made a later pb daemon start say
// "already running" and start nothing.
func TestServiceUninstallWithoutSystemdStopsTheSupervisor(t *testing.T) {
	withNoSystemd(t, true)
	originalRemove, originalSupervisor := removeDaemonService, removeUserSupervisor
	t.Cleanup(func() { removeDaemonService, removeUserSupervisor = originalRemove, originalSupervisor })
	var calls []string
	removeDaemonService = func(context.Context, string) error { calls = append(calls, "daemon"); return nil }
	removeUserSupervisor = func(context.Context) error { calls = append(calls, "supervisor"); return nil }
	cmd := serviceUninstallCommand()
	cmd.SetContext(context.Background())
	if err := cmd.RunE(cmd, nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(calls, ","); got != "daemon,supervisor" {
		t.Fatalf("calls = %q", got)
	}
	calls = nil
	hostruntimecmd.NoSystemd = func() bool { return false }
	if err := cmd.RunE(cmd, nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(calls, ","); got != "daemon" {
		t.Fatalf("with systemd: calls = %q", got)
	}
}

// After a container restart the supervisor may already run while the background daemon does not: pb daemon start
// starts the daemon either way.
func TestDaemonStartAlsoStartsTheBackgroundDaemon(t *testing.T) {
	var calls []string
	if err := startSupervisorThenDaemon(func() error { calls = append(calls, "supervisor"); return nil }, func() error { calls = append(calls, "daemon"); return nil }); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(calls, ","); got != "supervisor,daemon" {
		t.Fatalf("calls = %q", got)
	}
	failure := errors.New("supervisor failed")
	calls = nil
	if err := startSupervisorThenDaemon(func() error { return failure }, func() error { calls = append(calls, "daemon"); return nil }); !errors.Is(err, failure) || len(calls) != 0 {
		t.Fatalf("err = %v, calls = %v", err, calls)
	}
}
