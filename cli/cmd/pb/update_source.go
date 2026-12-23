package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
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
			return releaseCheckError(err)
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

// releaseCheckError names a release with no build for this platform (check, bundle); other errors pass through.
func releaseCheckError(err error) error {
	if errors.Is(err, bootstrap.ErrReleasePlatformUnpublished) {
		return commandRejection{reason: commandRejectUpdatePlatform, detail: runtime.GOOS + "/" + runtime.GOARCH}
	}
	return err
}

// fetchSignedReleaseVersion is the version this computer's server names, once our signed list confirms it: the server of the
// computer, or of the command line when it belongs nowhere. "" when the server names none.
func fetchSignedReleaseVersion(ctx context.Context) (string, error) {
	repository, err := buildinfo.ReleaseRepository()
	if err != nil {
		return "", commandRejection{reason: commandRejectCustomUpdate}
	}
	server, err := registeredServer()
	if err != nil {
		return "", err
	}
	if server == "" {
		cfg, err := config.Load("")
		if err != nil {
			return "", err
		}
		server = cfg.ServerURL
	}
	policy, err := api.FetchUpdatePolicy(ctx, server, nil)
	if err != nil {
		return "", &adminclient.Refusal{Message: "Your server cannot be reached, so pb cannot tell which version it needs. Try again when it answers.", Cause: err}
	}
	version := policy.ServerVersion
	if version == "" {
		return "", nil
	}
	directory, err := os.MkdirTemp("", "paperboat-update-check-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(directory)
	found, err := bootstrap.FetchVerifiedVersion(ctx, repository, directory, version, false, nil, time.Now())
	message := ""
	switch {
	case errors.Is(err, bootstrap.ErrVersionUnknown):
		message = "This server names a version of pb that does not exist. Tell your admin."
	case errors.Is(err, bootstrap.ErrVersionNotStable):
		message = version + " is not released for everybody yet. This computer gets it once it is."
	case err == nil && slices.Contains(found.Index.RevokedVersions, version):
		message = version + " was withdrawn. Your admin must update the server."
	}
	if message != "" {
		return "", &adminclient.Refusal{Message: message, Cause: err}
	}
	return version, err
}
