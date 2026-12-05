package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"github.com/spf13/cobra"
)

func suppliedInstallTimeout(platform string) time.Duration {
	if platform == "windows" {
		return elevation.RuntimeInstallDuration
	}
	return 3 * time.Minute
}

func platformInstallCommand() *cobra.Command {
	command := &cobra.Command{Use: "install", Short: "Install this executable and its local service", Args: commandArgs(cobra.NoArgs), SilenceUsage: true, SilenceErrors: true,
		RunE: func(c *cobra.Command, _ []string) error {
			if err := refuseMacRootInstall(runtime.GOOS, os.Geteuid()); err != nil {
				return err
			}
			if err := refuseRecipeInstallWithoutRoot(c); err != nil {
				return err
			}
			if err := installPreflightServer(c); err != nil {
				return err
			}
			executable, source, err := installDependenciesOf(c.Context()).runningSource()
			if err != nil {
				return err
			}
			directory, _ := c.Flags().GetString("install-dir")
			ctx, cancel := context.WithTimeout(c.Context(), suppliedInstallTimeout(runtime.GOOS))
			defer cancel()
			if err := windowsUninstallInFlight(ctx); err != nil {
				return err
			}
			var current bool
			installed, err := installDependenciesOf(ctx).installExecutable(withCurrentCheck(ctx, &current), executable, source, directory, selectedInstallServer(c))
			if err != nil {
				return err
			}
			noModifyPath, _ := c.Flags().GetBool("no-modify-path")
			if os.Getenv("PB_NO_MODIFY_PATH") != "" && os.Getenv("PB_NO_MODIFY_PATH") != "0" {
				noModifyPath = true
			}
			var pathFiles []string
			var pathErr error
			if add := installDependenciesOf(c.Context()).addToShellPath; add != nil {
				pathFiles, pathErr = add(filepath.Dir(installed), noModifyPath)
			}
			if pathErr != nil {
				fmt.Fprintf(c.ErrOrStderr(), "pb: could not add %s to every shell startup file (%v); add it to PATH yourself.\n", filepath.Dir(installed), pathErr)
			}
			if len(pathFiles) > 0 {
				fmt.Fprintf(c.ErrOrStderr(), "Added %s to PATH for new terminals (%s).\n", filepath.Dir(installed), strings.Join(pathFiles, ", "))
			}
			result := map[string]any{"executable": installed, "version": source.Version, "distribution": source.Distribution, "automatic_update_checks": source.AutomaticUpdates, "sha256": source.SHA256, "enrollment": "unchanged", "changed": !current}
			warnings := installedTrustWarnings(c.Context())
			if len(warnings) > 0 {
				result["browser_https"] = "trust_pending"
			}
			warnings = append(warnings, managedSSHInstallWarnings()...)
			if len(warnings) > 0 {
				result["warnings"] = warnings
			}
			asJSON, _ := c.Flags().GetBool("json")
			if asJSON {
				// The installers read only stdout's JSON; the person watching still sees why browser HTTPS is off.
				for _, warning := range warnings {
					fmt.Fprintln(c.ErrOrStderr(), warning)
				}
				return writeCLIJSON(c.OutOrStdout(), result)
			}
			for _, warning := range warnings {
				if _, err := fmt.Fprintln(c.ErrOrStderr(), warning); err != nil {
					return err
				}
			}
			// Install never signs in or pairs: say where this computer stands and the next step (2026-11-26: "Enrollment
			// is unchanged" on a revoked computer hid that only `pb login` would bring it back).
			next := "Sign-in and pairing are unchanged; `pb status` shows them."
			if installDependenciesOf(c.Context()).awaitingEnrollment(c.Context()) {
				next = "This computer is not signed in to Paperboat; run `pb login` to add it to your account."
			}
			if current {
				_, err = fmt.Fprintf(c.OutOrStdout(), "Paperboat %s is already installed at %s; nothing changed. %s\n", source.Version, installed, next)
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "Installed Paperboat %s at %s. Background update checks: %t. %s\n", source.Version, installed, source.AutomaticUpdates, next)
			return err
		}}
	command.Flags().String("install-dir", "", "absolute directory for the Unix pb command")
	command.Flags().Bool("json", false, "print installation result as JSON")
	command.Flags().Bool("no-modify-path", false, "do not add the pb directory to shell startup files (also PB_NO_MODIFY_PATH=1)")
	return command
}

// selectedInstallServer is the server chosen with --server, normalized, for the privileged install step
// (which learns the local access domain from it); empty uses the configured server (the install
// read the build's default server and failed against a staging server).
func selectedInstallServer(command *cobra.Command) string {
	server, err := config.NormalizeServerURL(workspaceServerOverride(command))
	if err != nil {
		return ""
	}
	return server
}

// refuseInvalidGivenServer refuses a --server that is given (non-blank) but not a valid server URL, before any
// step, with the same message as pair and install; a blank --server counts as not given. selectedInstallServer
// would otherwise drop it silently and keep the installed server.
func refuseInvalidGivenServer(command *cobra.Command) error {
	server := strings.TrimSpace(workspaceServerOverride(command))
	if server == "" {
		return nil
	}
	_, err := pairPreflightServerURL(server)
	return err
}

// refuseMacRootInstall stops `pb install`, `pb pair` and `pb update` as root on macOS before any step: the install is per user (launchd
// agents in the user's session), and a root install failed midway at the machine guard step.
func refuseMacRootInstall(platform string, euid int) error {
	if platform == "darwin" && euid == 0 {
		return commandRejection{reason: commandRejectMacRootInstall}
	}
	return nil
}

// refuseRecipeInstallWithoutRoot is pb pair's recipe preflight, run by pb install too: install.sh installs before it
// pairs, so a recipe install (PB_RECIPE) without root or passwordless sudo got sudo's password errors here and never
// reached pair's clear refusal (L30). Under --json the refusal is also printed in full on stderr, which the
// installer shows: the JSON message is cut at 240 characters.
func refuseRecipeInstallWithoutRoot(c *cobra.Command) error {
	// Without systemd (a container) pb install only places the binary, without sudo, and pb pair skips the preflight.
	if os.Getenv("PB_RECIPE") == "" || hostruntimecmd.NoSystemd() {
		return nil
	}
	err := authDependenciesOf(c.Context()).recipeInstallPreflight(c.Context())
	if err == nil {
		return nil
	}
	if asJSON, _ := c.Flags().GetBool("json"); asJSON {
		fmt.Fprintln(c.ErrOrStderr(), hostruntimecmd.RecipeNeedsRootMessage)
	}
	return usageError{err: err, publicMessage: hostruntimecmd.RecipeNeedsRootMessage, refusal: true}
}
