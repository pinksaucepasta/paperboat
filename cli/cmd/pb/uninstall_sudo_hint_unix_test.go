//go:build !windows

package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
)

// When the system runtime was not removed, uninstall keeps user state for the retry, and the retry needs root: the
// message says how to finish. Other failures keep the plain retry line.
func TestUninstallNamesSudoWhenTheSystemRuntimeWasNotRemoved(t *testing.T) {
	failed := uninstallCleanupError{err: errors.Join(
		uninstallStepFailure{name: uninstallSystemRuntimeStep, err: errors.New("complete uninstall requires administrator approval")},
		uninstallStepFailure{name: "remove user Paperboat state", err: errors.New("retained")},
	)}
	if message := failed.Error(); !strings.Contains(message, "Run `sudo pb uninstall` to finish removing Paperboat.") || strings.Contains(message, "Retry `pb uninstall`") {
		t.Fatalf("message = %q", message)
	}
	other := uninstallCleanupError{err: uninstallStepFailure{name: "stop local daemon", err: errors.New("busy")}}
	if message := other.Error(); !strings.HasSuffix(message, "Retry `pb uninstall`.") || strings.Contains(message, "sudo") {
		t.Fatalf("message = %q", message)
	}
}

// A failed system cleanup stage says why, not only which stage: the sessions failure showed no cause.
func TestUninstallNamesTheCauseOfAFailedSystemStage(t *testing.T) {
	report := hostruntimecmd.PurgeIncomplete{Stages: []string{"uninstall_sessions"}, Causes: []string{"uninstall_sessions: conflict (errno 39)"}}
	failed := uninstallCleanupError{err: uninstallStepFailure{name: uninstallSystemRuntimeStep, err: report}}
	if message := failed.Error(); !strings.Contains(message, "System cleanup stages that failed: uninstall_sessions. Causes: uninstall_sessions: conflict (errno 39).") {
		t.Fatalf("message = %q", message)
	}
}

// A missing sudo is named as such: no "Could not remove /usr/bin/sudo" and no "Run `sudo pb uninstall`" hint.
func TestUninstallWithoutSudoNamesTheMissingSudo(t *testing.T) {
	missing := &hostruntimecmd.AdministratorRequiredError{Step: "Removing the Paperboat system runtime", Reason: "sudo is not installed on this machine"}
	failed := uninstallCleanupError{err: uninstallStepFailure{name: uninstallSystemRuntimeStep, err: missing}}
	message := failed.Error()
	if !strings.Contains(message, "sudo is not installed on this machine") || strings.Contains(message, "Could not remove") || strings.Contains(message, "Run `sudo pb uninstall`") {
		t.Fatalf("message = %q", message)
	}
}

// An unreadable install record makes the root step refuse before removing anything; a plain retry fails the same
// way, so the message is the refusal's own way out, not "Run `sudo pb uninstall`", and no "Could not remove".
func TestUninstallShowsTheWayOutOfAnUnreadableInstallRecord(t *testing.T) {
	refused := &hostinstall.InstallRecordUnreadableError{Path: "/var/lib/paperboat/root/install.json", Err: errors.New("unexpected end of JSON input"),
		Fix: "sudo rm -f '/var/lib/paperboat/root/install.json'"}
	failed := uninstallCleanupError{err: errors.Join(
		uninstallStepFailure{name: uninstallSystemRuntimeStep, err: refused},
		uninstallStepFailure{name: "remove installed Paperboat product", err: errors.New("system runtime removal was not confirmed")},
	)}
	message := failed.Error()
	if !strings.Contains(message, "`sudo rm -f '/var/lib/paperboat/root/install.json'`") || !strings.Contains(message, "unexpected end of JSON input") ||
		strings.Contains(message, "to finish removing Paperboat") || strings.Contains(message, "Could not remove") {
		t.Fatalf("message = %q", message)
	}
}
