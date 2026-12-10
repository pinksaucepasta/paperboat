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

// fetchSignedReleaseVersion reads the version of the signed official release for this platform.
func fetchSignedReleaseVersion(ctx context.Context) (string, error) {
	repository, err := buildinfo.ReleaseRepository()
	if err != nil {
		return "", commandRejection{reason: commandRejectCustomUpdate}
	}
	directory, err := os.MkdirTemp("", "paperboat-update-check-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(directory)
	index, err := bootstrap.FetchVerifiedReleaseIndex(ctx, repository, directory, nil, time.Now())
	return index.Version, err
}
