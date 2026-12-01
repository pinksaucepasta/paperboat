//go:build !windows

package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Uninstall's sessions stage failed with purge_uninstall_sessions_failed on a normal running install: removing a live
// session owner's unit whose stop systemd refused (still deactivating) failed the whole uninstall. A unit that systemd
// then shows not running is removed; one still running after the retry fails.
func TestSystemdRemoveTreatsAStoppedUnitAsRemovedAfterARefusedStop(t *testing.T) {
	previous := systemdRemovalRetryDelay
	systemdRemovalRetryDelay = 0
	t.Cleanup(func() { systemdRemovalRetryDelay = previous })
	refused := &CommandError{Tool: "systemctl", Output: "Job for paperboat-session-owner-u1001.service canceled.", Cause: errors.New("exit status 1")}
	for _, tc := range []struct {
		name    string
		state   string
		wantErr bool
	}{
		{"stopped after the retry", "LoadState=loaded\nUnitFileState=disabled\nActiveState=inactive\nSubState=dead\n", false},
		{"deactivating counts as not running", "LoadState=loaded\nUnitFileState=disabled\nActiveState=deactivating\nSubState=stop-sigterm\n", false},
		{"still running", "LoadState=loaded\nUnitFileState=enabled\nActiveState=active\nSubState=running\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// calls: 0 disable --now (refused), 1 retry (refused), 2 show, then daemon-reload and reset-failed.
			runner := &outputCommandRunner{errors: []error{refused, refused}, outputs: []string{"", "", tc.state}}
			controller := SystemdController{Runner: runner, Unit: "paperboat-session-owner-u1001.service"}
			err := controller.Remove(context.Background(), filepath.Join(t.TempDir(), "absent.service"))
			if (err != nil) != tc.wantErr {
				t.Fatalf("Remove err = %v, want error %t (calls %q)", err, tc.wantErr, runner.calls)
			}
			if len(runner.calls) < 3 || runner.calls[1][1] != "disable" || runner.calls[2][1] != "show" {
				t.Fatalf("calls = %q, want a retry and an inspect", runner.calls)
			}
		})
	}
}

// A container without systemd: systemctl missing, or "not been booted with systemd". Nothing can be installed there,
// so removing a system unit is done (G-07 root container).
func TestSystemdRemoveWithoutSystemdIsDone(t *testing.T) {
	for _, failure := range []*CommandError{
		{Tool: "systemctl", Output: "System has not been booted with systemd as init system (PID 1). Can't operate.\nFailed to connect to bus: Host is down", Cause: errors.New("exit status 1")},
		{Tool: "systemctl", Cause: &os.PathError{Op: "fork/exec", Path: "/usr/bin/systemctl", Err: os.ErrNotExist}},
	} {
		runner := &outputCommandRunner{errors: []error{failure, failure, failure}}
		controller := SystemdController{Runner: runner, Unit: "paperboat-hostd-u0.service"}
		if err := controller.Remove(context.Background(), filepath.Join(t.TempDir(), "absent.service")); err != nil {
			t.Fatalf("Remove without systemd (%q) = %v", failure.Output, err)
		}
	}
}
