package main

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

// pb status on a computer whose daemon service is not registered; any failure beside it is still reported.
func TestAMissingDaemonServiceIsNotReported(t *testing.T) {
	windows := fmt.Errorf("%w: %w", localdaemon.ErrServiceNotInstalled, syscall.Errno(1060))
	for name, err := range map[string]error{"unix": daemonStopped(localdaemon.ErrServiceNotInstalled), "windows": daemonStopped(windows)} {
		if classifyCommandFailure(err).kind == commandUnexpected {
			t.Errorf("%s: a missing daemon service is reported as unexpected", name)
		}
	}
	for name, err := range map[string]error{
		"failure beside it": errors.Join(localdaemon.ErrServiceNotInstalled, errors.New("bug")),
		"errno alone":       errors.Join(syscall.Errno(1060), errors.New("bug")),
		"errno unexplained": fmt.Errorf("query service: %w", syscall.Errno(1060)),
	} {
		if classifyCommandFailure(err).kind != commandUnexpected {
			t.Errorf("%s: a genuine failure is no longer reported", name)
		}
	}
}

// GO-4T through pb install: sudo refusing is neither a crash nor a setup failure; a failed step still is.
func TestASudoRefusalFromInstallIsNotCaptured(t *testing.T) {
	// The only exported constructor of the authored failure sudoRefusal returns.
	refused := hostruntimecmd.StillFinishingFailure("refused", &hostruntimecmd.AdministratorRequiredError{Step: "Installing", Reason: "sudo needs a password"}, &exec.ExitError{})
	failure := classifyCommandFailure(refused)
	if failure.kind != commandRejected || capturesSetupFailure(failure.kind, "install", failure.owner) {
		t.Fatalf("kind = %v, captured as setup failure = %v", failure.kind, capturesSetupFailure(failure.kind, "install", failure.owner))
	}
	if classifyCommandFailure(errors.Join(refused, errors.New("bug"))).kind != commandUnexpected {
		t.Fatal("a failure beside the refusal is no longer reported")
	}
	if classifyCommandFailure(hostruntimecmd.StillFinishingFailure("installing failed", &exec.ExitError{})).kind != commandUnexpected {
		t.Fatal("a failed install step is no longer reported")
	}
}
