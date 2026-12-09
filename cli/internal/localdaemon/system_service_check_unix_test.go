//go:build darwin || linux

package localdaemon

import (
	"context"
	"errors"

	"path/filepath"
	"strings"
	"testing"

	hostservice "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// Non-root commands write no unit file: the privileged install step owns the daemon unit. They only check it.
func TestInstallSystemServiceOnlyChecksTheUnit(t *testing.T) {
	root := t.TempDir()
	original, originalHome, originalDisabled := inspectSystemService, daemonContainerHome, daemonServiceDisabled
	t.Cleanup(func() {
		inspectSystemService, daemonContainerHome, daemonServiceDisabled = original, originalHome, originalDisabled
	})
	daemonContainerHome = func() string { return "" } // CI containers have no systemd
	originalRestart, restarts := restartBoundDaemon, 0
	t.Cleanup(func() { restartBoundDaemon = originalRestart })
	restartBoundDaemon = func(context.Context) error { restarts++; return nil }
	disabled := false
	daemonServiceDisabled = func(context.Context) bool { return disabled }
	installed := false
	inspectSystemService = func(context.Context, string) (ServiceState, error) { return ServiceState{Installed: installed}, nil }
	if err := InstallSystemService(context.Background(), "/usr/local/bin/pb", filepath.Join(root, "config.json"), "https://example.test"); !errors.Is(err, ErrSystemServiceMissing) {
		t.Fatalf("missing unit: err = %v", err)
	}
	installed = true
	restore, err := ReplaceSystemService(context.Background(), "/usr/local/bin/pb", "", "", "1.2.3")
	if err != nil || restore == nil || restore(context.Background()) != nil {
		t.Fatalf("installed unit: err = %v", err)
	}
	if restarts != 0 {
		t.Fatalf("an install that already restarted the daemon restarted it again (%d)", restarts)
	}
	if _, err := ReplaceSystemService(context.Background(), "/usr/local/bin/pb", "", "", ""); err != nil || restarts != 1 {
		t.Fatalf("binding a new enrollment: restarts = %d, err = %v", restarts, err)
	}
	disabled = true
	if _, err := ReplaceSystemService(context.Background(), "/usr/local/bin/pb", "", "", ""); !errors.Is(err, hostservice.ErrServiceDisabled) {
		t.Fatalf("disabled unit: err = %v", err)
	}
}

// pb uninstall must stop the system daemon before it frees the daemon's addresses (a running daemon holds its
// socket), while pb service uninstall, which leaves the unit installed, stops nothing.
func TestRemoveSystemServiceStopsTheDaemonBeforeFreeingItsAddresses(t *testing.T) {
	originalHome, originalStop, originalCleanup := daemonContainerHome, stopSystemDaemon, cleanupDaemonAddresses
	t.Cleanup(func() {
		daemonContainerHome, stopSystemDaemon, cleanupDaemonAddresses = originalHome, originalStop, originalCleanup
	})
	daemonContainerHome = func() string { return "" }
	var calls []string
	var stopErr error
	stopSystemDaemon = func(context.Context, string) error { calls = append(calls, "stop"); return stopErr }
	cleanupDaemonAddresses = func(context.Context) error { calls = append(calls, "cleanup"); return nil }
	if err := RemoveSystemService(context.Background(), "/usr/local/bin/pb"); err != nil || strings.Join(calls, ",") != "stop,cleanup" {
		t.Fatalf("calls = %v, err = %v", calls, err)
	}
	calls, stopErr = nil, errors.New("not permitted")
	if err := RemoveSystemService(context.Background(), "/usr/local/bin/pb"); !errors.Is(err, stopErr) || strings.Join(calls, ",") != "stop" {
		t.Fatalf("a daemon that was not stopped: calls = %v, err = %v", calls, err)
	}
	calls = nil
	if err := UninstallSystemService(context.Background(), "/usr/local/bin/pb"); err != nil || len(calls) != 0 {
		t.Fatalf("pb service uninstall: calls = %v, err = %v", calls, err)
	}
}

// pb doctor --repair after pb service stop: the installed, stopped unit is started; a running or missing one is not,
// and without systemd nothing is asked of a service manager (G-27 Linux and macOS, 2026-12-08).
func TestStartStoppedSystemServiceStartsOnlyAStoppedInstalledUnit(t *testing.T) {
	originalInspect, originalStart, originalHome := inspectSystemService, startSystemService, daemonContainerHome
	t.Cleanup(func() {
		inspectSystemService, startSystemService, daemonContainerHome = originalInspect, originalStart, originalHome
	})
	daemonContainerHome = func() string { return "" }
	var state ServiceState
	inspectSystemService = func(context.Context, string) (ServiceState, error) { return state, nil }
	starts := 0
	startSystemService = func(context.Context, string) error { starts++; return nil }
	ctx := context.Background()
	state = ServiceState{Installed: true}
	if err := StartStoppedSystemService(ctx, "/usr/local/bin/pb"); err != nil || starts != 1 {
		t.Fatalf("stopped unit: starts=%d err=%v", starts, err)
	}
	state = ServiceState{Installed: true, Running: true}
	if err := StartStoppedSystemService(ctx, "/usr/local/bin/pb"); err != nil || starts != 1 {
		t.Fatalf("running unit: starts=%d err=%v", starts, err)
	}
	state = ServiceState{}
	if err := StartStoppedSystemService(ctx, "/usr/local/bin/pb"); !errors.Is(err, ErrSystemServiceMissing) || starts != 1 {
		t.Fatalf("missing unit: starts=%d err=%v", starts, err)
	}
	daemonContainerHome = func() string { return t.TempDir() }
	state = ServiceState{Installed: true}
	if err := StartStoppedSystemService(ctx, "/usr/local/bin/pb"); err != nil || starts != 1 {
		t.Fatalf("container: starts=%d err=%v", starts, err)
	}
}
