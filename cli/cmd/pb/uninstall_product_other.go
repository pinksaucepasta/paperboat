//go:build !windows

package main

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/spf13/cobra"
)

// platformUninstallHelper exists on Windows only: there the cleanup helper is copied before the product is removed.
type platformUninstallHelper struct{}

func stagePlatformUninstallHelper(context.Context) *platformUninstallHelper {
	return &platformUninstallHelper{}
}

func (*platformUninstallHelper) discardUnlessLaunched() {}

// platformUninstallPreflight is Windows only: there the cleanup helper must be able to outlive this process.
func platformUninstallPreflight() error { return nil }

// productEUID is os.Geteuid; tests replace it.
var productEUID = os.Geteuid

func removePlatformProductInstallation(ctx context.Context, _ *cobra.Command, _ *platformUninstallHelper, _ []string, _ io.Writer) (string, error) {
	if productEUID() == 0 {
		// Root never deletes by path in a home (rootFixedPathsOnly): sudo keeps the login user's HOME, whose .ssh root
		// does not own, so this step failed every `sudo pb uninstall` on macOS. hostinstall.CleanUserHome, run as the
		// login user, removes the locks.
		return "", nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return "", managedssh.CleanupUnusedLocks(ctx, home, uint32(os.Geteuid()))
}

func platformUninstallSuccessMessage() string {
	return "Paperboat was completely removed."
}

func platformProductHandoffRequired() bool { return false }

// platformUserRemovalRoots: on Linux and macOS the user's own process removes its state wherever it is.
func platformUserRemovalRoots(paths []string) []string { return paths }

func platformRequiresConfirmedDaemonStop() bool { return true }

func platformUninstallHelperCommand() *cobra.Command {
	return &cobra.Command{Use: "__complete-uninstall", Hidden: true, RunE: func(*cobra.Command, []string) error {
		return errors.New("deferred uninstall is only available on Windows")
	}}
}

// platformKeptOpenSSH: only Windows pairing installs OpenSSH.
func platformKeptOpenSSH() (string, bool) { return "", false }

// platformRuntimeUninstall removes the installation.
var platformRuntimeUninstall = hostinstall.Uninstall
