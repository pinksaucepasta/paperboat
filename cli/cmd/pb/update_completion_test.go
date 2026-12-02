//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
	"github.com/pinksaucepasta/paperboat/cli/internal/liveconnections"
	"github.com/spf13/cobra"
)

// F14-08 device finding: an offline bundle installed (version changed, doctor 0)
// but the command exited 1 with the generic text, inviting a repeat of an
// update that had already landed.
func TestUpdateFromReportsFailuresAfterTheInstallLanded(t *testing.T) {
	directory := t.TempDir()
	notAProgram := filepath.Join(directory, "pb")
	if err := os.WriteFile(notAProgram, []byte("not an executable"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx := withUpdateDependencies(t.Context(), func(deps *updateDependencies) {
		deps.install = func(context.Context, string, installsource.Source, string, bool, string, string) (string, error) {
			return notAProgram, nil
		}
	})
	bundle := filepath.Join(directory, "release.pb-update")
	if err := os.WriteFile(bundle, []byte("bundle"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := &cobra.Command{Use: "update"}
	command.Flags().Bool("json", true, "")
	err := installStagedUpdateSource(command, ctx, bundle, false)
	failure := classifyCommandFailure(err)
	message := commandFailureMessage(err, failure)
	if !strings.Contains(message, "was updated") || !strings.Contains(message, "pb doctor") {
		t.Fatalf("message=%q err=%v", message, err)
	}
	encoded := classifyCLIJSONFailure(err, failure)
	raw, _ := json.Marshal(encoded)
	if encoded.Code != "update_installed_unverified" || encoded.StateChanged != true || !strings.Contains(string(raw), "do not repeat") {
		t.Fatalf("json=%s", raw)
	}
}

func TestUpdateFromSaysWhenItIsAlreadyOnThatVersion(t *testing.T) {
	actual := installsource.Source{Version: "2026.10.20.12", Distribution: installsource.Official}
	for _, test := range []struct{ previous, want string }{
		{"2026.10.20.12", "Paperboat is already on 2026.10.20.12"},
		{"2026.10.20.8", "Updated Paperboat from 2026.10.20.8 to 2026.10.20.12."},
	} {
		var out bytes.Buffer
		command := &cobra.Command{Use: "update"}
		command.Flags().Bool("json", false, "")
		command.SetOut(&out)
		if err := writeUpdateFromResult(command, test.previous, "/home/u/.local/bin/pb", actual); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), test.want) {
			t.Fatalf("previous %s: output %q lacks %q", test.previous, out.String(), test.want)
		}
	}
	var out bytes.Buffer
	command := &cobra.Command{Use: "update"}
	command.Flags().Bool("json", true, "")
	command.SetOut(&out)
	if err := writeUpdateFromResult(command, actual.Version, "/x/pb", actual); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"changed":false`) {
		t.Fatalf("json %q does not say nothing changed", out.String())
	}
}

// F14-02: an update refused because SSH connections are open says how many and that --force ends
// them, in text and in JSON, and it is a retryable refusal that changed nothing.
func TestUpdateRefusedForOpenConnectionsNamesThemAndForce(t *testing.T) {
	refusal := &updated.ControlError{Code: "active_terminal_sessions", Message: "Paperboat is busy: 2 open SSH connections. Wait, close them, or use --force."}
	err := updateControlFailure("install approved update", refusal)
	failure := classifyCommandFailure(err)
	if failure.kind != commandRejected || commandFailureMessage(err, failure) != refusal.Message {
		t.Fatalf("kind=%v message=%q", failure.kind, commandFailureMessage(err, failure))
	}
	result := classifyCLIJSONError(err)
	if result.StateChanged != false || !result.Retryable || result.Message != refusal.Message || !strings.Contains(result.Recovery, "--force") {
		t.Fatalf("json = %+v", result)
	}
	// Terminal sessions keep their own, older wording.
	terminal := updateControlFailure("install approved update", &updated.ControlError{Code: "active_terminal_sessions", Message: "update is waiting for running or detached terminal sessions to finish"})
	if strings.Contains(commandFailureMessage(terminal, classifyCommandFailure(terminal)), "open SSH") {
		t.Fatal("terminal-session refusal gained ssh wording")
	}
}

// F14-03: an update that cannot be staged because the disk is full says so and that nothing changed,
// instead of telling the user to approve administrator access.
func TestUpdateOnAFullDiskNamesTheDiskAndNothingChanged(t *testing.T) {
	err := fmt.Errorf("install: %w", hostinstall.ErrInsufficientSpace)
	failure := classifyCommandFailure(err)
	message := commandFailureMessage(err, failure)
	if failure.kind != commandRejected || !strings.Contains(message, "not enough free disk space") || !strings.Contains(message, "Nothing was changed") || strings.Contains(message, "administrator") {
		t.Fatalf("kind=%v message=%q", failure.kind, message)
	}
	result := classifyCLIJSONError(err)
	if result.Code != "insufficient_disk_space" || result.StateChanged != false || result.Retryable || !strings.Contains(result.Recovery, "Free disk space") {
		t.Fatalf("json = %+v", result)
	}
}

// F14-03 (Windows device, full system disk): the copy of the update into the temporary directory failed with the
// disk-full error and was reported as "the update cannot be read".
func TestUpdateStagingOnAFullDiskIsReportedAsDiskFullNotUnreadable(t *testing.T) {
	staging := &os.PathError{Op: "write", Path: "input", Err: syscall.ENOSPC}
	err := stagingFailure(fmt.Errorf("manual input could not be staged: %w", staging), errors.New("unreadable"))
	failure := classifyCommandFailure(err)
	message := commandFailureMessage(err, failure)
	if !strings.Contains(message, "not enough free disk space") || strings.Contains(message, "cannot be read") {
		t.Fatalf("message = %q", message)
	}
	if result := classifyCLIJSONError(err); result.Code != "insufficient_disk_space" || result.StateChanged != false {
		t.Fatalf("json = %+v", result)
	}
	mkdir := stagingFailure(&os.PathError{Op: "mkdir", Path: "/tmp/paperboat-update-1", Err: syscall.ENOSPC}, errors.New("unreadable"))
	if mkdir != hostinstall.ErrInsufficientSpace {
		t.Fatalf("a full disk while creating the staging directory was reported as %v", mkdir)
	}
	if other := stagingFailure(errors.New("not an executable"), errors.New("unreadable")); other.Error() != "unreadable" {
		t.Fatal("an unrelated failure was taken for a full disk")
	}
}

// F14-02: `pb update --from` ends open SSH connections too, so it refuses unless forced, and installs
// when none are open or the daemon cannot say.
func TestUpdateFromRefusesWhileSSHConnectionsAreOpen(t *testing.T) {
	installs := 0
	var openConnections func(context.Context) (liveconnections.Counts, error)
	ctx := withUpdateDependencies(t.Context(), func(deps *updateDependencies) {
		deps.install = func(context.Context, string, installsource.Source, string, bool, string, string) (string, error) {
			installs++
			return "", errors.New("stop after the install was attempted")
		}
		deps.openConnections = func(ctx context.Context) (liveconnections.Counts, error) {
			return openConnections(ctx)
		}
	})
	bundle := filepath.Join(t.TempDir(), "release.pb-update")
	if err := os.WriteFile(bundle, []byte("bundle"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := &cobra.Command{Use: "update"}
	command.Flags().Bool("json", false, "")

	openConnections = func(context.Context) (liveconnections.Counts, error) {
		return liveconnections.Counts{SSH: 2}, nil
	}
	err := installStagedUpdateSource(command, ctx, bundle, false)
	failure := classifyCommandFailure(err)
	if installs != 0 || failure.kind != commandRejected || commandFailureMessage(err, failure) != "Paperboat is busy: 2 open SSH connections. Wait, close them, or use --force." {
		t.Fatalf("installs=%d kind=%v message=%q", installs, failure.kind, commandFailureMessage(err, failure))
	}
	if err = installStagedUpdateSource(command, ctx, bundle, true); installs != 1 {
		t.Fatalf("--force did not proceed: installs=%d err=%v", installs, err)
	}
	openConnections = func(context.Context) (liveconnections.Counts, error) { return liveconnections.Counts{}, nil }
	_ = installStagedUpdateSource(command, ctx, bundle, false)
	openConnections = func(context.Context) (liveconnections.Counts, error) {
		return liveconnections.Counts{SSH: 5}, errors.New("daemon cannot answer")
	}
	_ = installStagedUpdateSource(command, ctx, bundle, false)
	if installs != 3 {
		t.Fatalf("an idle daemon or one that cannot answer blocked the install: installs=%d", installs)
	}
}

// F14-03: an update whose new version's daemon cannot start is rolled back and says so plainly.
func TestUpdateWhoseDaemonCannotStartIsReportedAsRolledBack(t *testing.T) {
	err := fmt.Errorf("install: %w", hostinstall.ErrUpdateNotReady)
	failure := classifyCommandFailure(err)
	message := commandFailureMessage(err, failure)
	if failure.kind != commandRejected || !strings.Contains(message, "previous version was restored") || !strings.Contains(message, "nothing was changed") || strings.Contains(message, "administrator") || strings.Contains(message, "printed above") {
		t.Fatalf("kind=%v message=%q", failure.kind, message)
	}
	result := classifyCLIJSONError(err)
	if result.Code != "update_rolled_back" || result.StateChanged != false || !result.Retryable {
		t.Fatalf("json = %+v", result)
	}
}

// A rolled-back update names the step that failed in its message and its JSON error: with --json nothing is printed above it.
func TestRolledBackUpdateCarriesItsFailedStep(t *testing.T) {
	const step = "authentication: This session cannot read the operating system's credential store"
	err := fmt.Errorf("install: %w", &hostinstall.UpdateNotReadyError{Step: step})
	if message := commandFailureMessage(err, classifyCommandFailure(err)); !strings.Contains(message, "failed step: "+step) || strings.Contains(message, "printed above") {
		t.Fatalf("message = %q", message)
	}
	result := classifyCLIJSONError(err)
	if result.Code != "update_rolled_back" || result.FailedStep != step || !strings.Contains(result.Message, step) || !result.Retryable {
		t.Fatalf("json = %+v", result)
	}
	if bare := classifyCLIJSONError(hostinstall.ErrUpdateNotReady); bare.Code != "update_rolled_back" || bare.FailedStep != "" {
		t.Fatalf("a rollback without a step = %+v", bare)
	}
}

// A bundle install keeps whatever automatic-update setting the machine had; the CLI cannot see it, so it does not claim one.
func TestUpdateFromABundleDoesNotClaimAnAutomaticUpdateSetting(t *testing.T) {
	var out bytes.Buffer
	command := &cobra.Command{Use: "update"}
	command.Flags().Bool("json", true, "")
	command.SetOut(&out)
	official := installsource.Source{Version: "2026.10.20.12", Distribution: installsource.Official}
	if err := writeUpdateFromResult(command, "2026.10.20.8", "/x/pb", official); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "automatic_update_checks") {
		t.Fatalf("an official bundle install reported a setting it cannot know: %s", out.String())
	}
	out.Reset()
	custom := installsource.Source{Version: "dev", Distribution: installsource.Custom}
	if err := writeUpdateFromResult(command, "2026.10.20.8", "/x/pb", custom); err != nil || !strings.Contains(out.String(), `"automatic_update_checks":false`) {
		t.Fatalf("a custom install must still report its setting: %v %s", err, out.String())
	}
}

type steppedInstallFailure struct{}

func (steppedInstallFailure) Error() string {
	return "installing failed at step: install Paperboat machine guard"
}
func (steppedInstallFailure) FailedStep() string { return "install Paperboat machine guard" }

// An install step failure carries its step into the JSON error and never points at output --json does not print.
func TestInstallStepFailureJSONCarriesItsFailedStep(t *testing.T) {
	result := classifyCLIJSONError(fmt.Errorf("install: %w", steppedInstallFailure{}))
	if result.FailedStep != "install Paperboat machine guard" || strings.Contains(result.Message, "printed above") {
		t.Fatalf("json = %+v", result)
	}
}

func TestUpdateControlFailureExplainsQuarantinedRelease(t *testing.T) {
	err := updateControlFailure("install approved update", &updated.ControlError{Code: "release_quarantined"})
	if err == nil || err.Error() != "This version was rolled back on this machine after a failed update, so it will not be installed again; a newer release will install normally." {
		t.Fatalf("quarantined release error = %v", err)
	}
}

func TestQuarantinedRefusalNamesTheRequestedVersion(t *testing.T) {
	err := withQuarantinedVersion(updateControlFailure("install approved update", &updated.ControlError{Code: "release_quarantined"}), "2026.11.30.2")
	want := "Version 2026.11.30.2 was rolled back on this machine after a failed update, so it will not be installed again; a newer release will install normally."
	if err == nil || err.Error() != want {
		t.Fatalf("quarantined release error = %v", err)
	}
	if other := withQuarantinedVersion(errors.New("x"), "1"); other.Error() != "x" {
		t.Fatalf("non-quarantine error changed: %v", other)
	}
}

// After a rolled-back update, `pb update --json` answered control_request_failed with the generic message instead of
// the quarantine refusal (proof-final-winpool-14-rollback.out, 2 Dec).
func TestDownloadQuarantinedReleaseAnswersReleaseQuarantined(t *testing.T) {
	err := updateControlFailure("download signed update", &updated.ControlError{Code: "release_quarantined", Message: "worker release is quarantined"})
	encoded := classifyCLIJSONFailure(err, classifyCommandFailure(err))
	raw, _ := json.Marshal(encoded)
	if encoded.Code != "release_quarantined" || !strings.Contains(encoded.Message, "rolled back") {
		t.Fatalf("json=%s", raw)
	}
}
