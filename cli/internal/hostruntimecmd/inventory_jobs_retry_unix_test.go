//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// stubSystemdListing makes the Linux listing run fn with no retry wait.
func stubSystemdListing(t *testing.T, fn func(context.Context) ([]byte, error)) {
	t.Helper()
	booted, show, wait := systemdBooted, systemctlShow, systemdListWait
	systemdBooted = func() bool { return true }
	systemctlShow = fn
	systemdListWait = 0
	t.Cleanup(func() { systemdBooted, systemctlShow, systemdListWait = booted, show, wait })
}

func exitError(t *testing.T) *exec.ExitError {
	t.Helper()
	var exit *exec.ExitError
	if err := exec.Command("/bin/sh", "-c", "exit 1").Run(); !errors.As(err, &exit) {
		t.Fatalf("want an ExitError, got %v", err)
	}
	exit.Stderr = []byte("Failed to get properties: unit is reloading\n")
	return exit
}

// GO-4C: a systemctl show that fails while units restart must not fail the inventory.
func TestHostJobsRetriesTransientSystemctlFailure(t *testing.T) {
	exit, calls := exitError(t), 0
	stubSystemdListing(t, func(context.Context) ([]byte, error) {
		calls++
		if calls < 3 {
			return nil, exit
		}
		return []byte("Id=paperboat.service\nMainPID=42\n"), nil
	})
	jobs, err := hostJobs(unixPurgePlan{platform: "linux"})(context.Background())
	if err != nil {
		t.Fatalf("hostJobs: %v", err)
	}
	if jobs[42] != "paperboat.service" || calls != 3 {
		t.Fatalf("jobs %v after %d calls", jobs, calls)
	}
}

func TestHostJobsPersistentSystemctlFailureKeepsStderr(t *testing.T) {
	exit, calls := exitError(t), 0
	stubSystemdListing(t, func(context.Context) ([]byte, error) { calls++; return nil, exit })
	_, err := hostJobs(unixPurgePlan{platform: "linux"})(context.Background())
	var got *exec.ExitError
	if !errors.As(err, &got) || !strings.Contains(err.Error(), "unit is reloading") || calls != systemdListAttempts {
		t.Fatalf("err %v after %d calls", err, calls)
	}
}
