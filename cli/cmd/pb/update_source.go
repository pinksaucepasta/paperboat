package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workerupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/spf13/cobra"
)

func updateBundleCommand() *cobra.Command {
	command := &cobra.Command{Use: "bundle --output <file.pb-update>", Short: "Save an official update and its signed proof for offline installation", Args: commandArgs(cobra.NoArgs), RunE: func(command *cobra.Command, _ []string) error {
		output, _ := command.Flags().GetString("output")
		if output == "" {
			return localArgumentError("--output is required: name the new file, for example `pb update bundle --output paperboat.pb-update`")
		}
		if !strings.EqualFold(filepath.Ext(output), ".pb-update") {
			return localArgumentError("--output must name a .pb-update file")
		}
		output, err := filepath.Abs(output)
		if err != nil {
			return err
		}
		if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
			return localArgumentError("the bundle output already exists; choose a new file name")
		}
		ctx, cancel := context.WithTimeout(command.Context(), 15*time.Minute)
		defer cancel()
		// Each export owns isolated metadata; it never mutates an installation's
		// protected verifier or races its updater. The receiver enforces its floors.
		state, err := os.MkdirTemp("", "paperboat-update-proof-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(state)
		repository, err := buildinfo.ReleaseRepository()
		if err != nil {
			return err
		}
		index, err := bootstrap.ExportUpdateBundle(ctx, repository, state, output, nil, time.Now())
		if err != nil {
			return bundleExportError(err)
		}
		if jsonOutput, _ := command.Flags().GetBool("json"); jsonOutput {
			return writeCLIJSON(command.OutOrStdout(), map[string]any{"output": output, "version": index.Version, "platform": index.Platform, "architecture": index.Architecture, "install_with": "pb update --from " + output})
		}
		_, err = fmt.Fprintf(command.OutOrStdout(), "Saved Paperboat %s (%s/%s) to %s.\nInstall offline with: pb update --from %s\n", index.Version, index.Platform, index.Architecture, output, output)
		return err
	}}
	command.Flags().String("output", "", "new .pb-update file for this platform")
	command.Flags().Bool("json", false, "print JSON")
	return command
}

func bundleExportError(err error) error {
	if errors.Is(err, bootstrap.ErrReleasePlatformUnpublished) {
		return commandRejection{reason: commandRejectUpdatePlatform, detail: runtime.GOOS + "/" + runtime.GOARCH}
	}
	return err
}

// activationRefusal says an update is being activated (the JSON code stays update_busy).
func activationRefusal(response updated.ControlResponse, cause error) error {
	update := "an update"
	if response.Transaction.CandidateVersion != "" {
		update += " to " + response.Transaction.CandidateVersion
	}
	state := response.Transaction
	if activationOverdue(state, time.Now()) {
		return commandRejection{reason: commandRejectUpdateActivating, cause: cause, detail: "A" + update[1:] + " has not finished its health check after 10 minutes. Run `pb doctor`, and `pb update status` to see whether it recovered."}
	}
	finishing := strings.TrimPrefix(activationFinishingText(state.HealthDeadline, time.Now()), "installed, ")
	return commandRejection{reason: commandRejectUpdateActivating, cause: cause, detail: "A" + update[1:] + " is in progress: " + finishing + ". Run `pb update status` to follow it, and `pb update` again once it has finished."}
}

// activationWindow is the signed stability window (releasepolicy StabilityWindowSeconds) that bounds an activation;
// activationMargin is the most the updater's health watch runs past it (workerupdate.stabilityCompletionMargin).
const (
	activationWindow = 10 * time.Minute
	activationMargin = 30 * time.Second
)

// activationOverdue reports an activation past the end of its health watch: the recorded deadline, or without one
// the signed window from the activation's start, plus the watch's margin.
func activationOverdue(state workerupdate.TransactionState, now time.Time) bool {
	end := state.HealthDeadline
	if end.IsZero() {
		if state.UpdatedAt.IsZero() {
			return false
		}
		end = state.UpdatedAt.Add(activationWindow)
	}
	return now.After(end.Add(activationMargin))
}

// updaterActivation reads the updater's status within a few seconds: status answers without the control lock an
// activation holds, where a check or install waits behind it.
func updaterActivation(ctx context.Context) (updated.ControlResponse, error) {
	client, err := newUpdateControlClient(ctx, 5*time.Second)
	if err != nil {
		return updated.ControlResponse{}, err
	}
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return client.Status(probe)
}

// updateActivating reports whether an activation is finishing; a status that cannot be read counts as not activating,
// except on Windows, where the activator closes the updater's pipe while it switches services and SCM state still says.
func updateActivating(ctx context.Context) (bool, updated.ControlResponse) {
	response, err := updaterActivation(ctx)
	if err != nil {
		running, _ := updateDependenciesOf(ctx).activating()
		return running, updated.ControlResponse{}
	}
	return response.Activating, response
}

// activationPollInterval is how often waitForActivation looks again; tests shorten it.
var activationPollInterval = 2 * time.Second

// waitForActivation waits, showing a spinner with the step and elapsed time, while an activation is finishing, then
// returns so the caller continues (a check reports, an update proceeds or says it is current). Only an activation that
// is overdue (or outlives a full window while pb waits) is refused, with the activation's own explanation.
func waitForActivation(command *cobra.Command, ctx context.Context) error {
	activating, response := updateActivating(ctx)
	if !activating {
		return nil
	}
	end := hostruntimecmd.StartWaitStep(command.ErrOrStderr(), "Waiting for the current update to finish activating...")
	deadline := time.Now().Add(activationWindow + activationMargin)
	for activating {
		if time.Now().After(deadline) || activationOverdue(response.Transaction, time.Now()) {
			end(false)
			return activationRefusal(response, hostdproto.ErrMaintenanceBusy)
		}
		select {
		case <-ctx.Done():
			end(false)
			return ctx.Err()
		case <-time.After(activationPollInterval):
		}
		activating, response = updateActivating(ctx)
	}
	end(true)
	return nil
}

// fetchSignedReleaseVersion reads the version of the signed official release for this platform.
func fetchSignedReleaseVersion(ctx context.Context) (string, error) {
	repository, err := buildinfo.ReleaseRepository()
	if err != nil {
		return "", err
	}
	directory, err := os.MkdirTemp("", "paperboat-update-check-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(directory)
	index, err := bootstrap.FetchVerifiedReleaseIndex(ctx, repository, directory, nil, time.Now())
	return index.Version, err
}
