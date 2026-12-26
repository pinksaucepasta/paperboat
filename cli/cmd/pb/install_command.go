package main

import (
	"context"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsbuild"
	"os"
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
			if err := windowsbuild.RefuseUnsupportedWindows(); err != nil {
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
			ctx, cancel := context.WithTimeout(c.Context(), suppliedInstallTimeout(runtime.GOOS))
			defer cancel()
			if err := windowsUninstallInFlight(ctx); err != nil {
				return err
			}
			var current bool
			noMenuBar, _ := c.Flags().GetBool("no-menu-bar")
			ctx = hostruntimecmd.WithMenuBarChoice(withCurrentCheck(ctx, &current), noMenuBar)
			installed, err := installDependenciesOf(ctx).installExecutable(ctx, executable, source, selectedInstallServer(c))
			if err != nil {
				return err
			}
			startMenuApp(noMenuBar)
			result := map[string]any{"executable": installed, "version": source.Version, "distribution": source.Distribution, "automatic_update_checks": source.AutomaticUpdates, "sha256": source.SHA256, "enrollment": "unchanged", "changed": !current}
			warnings := installedTrustWarnings(c.Context(), c.ErrOrStderr(), true)
			if len(warnings) > 0 {
				result["browser_https"] = "trust_pending"
			}
			warnings = append(warnings, managedSSHInstallWarnings()...)
			if len(warnings) > 0 {
				result["warnings"] = warnings
			}
			if said := installDependenciesOf(ctx).gitSSH(ctx, installed); said != "" {
				result["git_for_windows"] = said
				fmt.Fprintln(c.ErrOrStderr(), said)
			}
			awaiting := installDependenciesOf(c.Context()).awaitingEnrollment(c.Context())
			skill := installDependenciesOf(ctx).agentSkill(ctx, installed)
			if len(skill) > 0 {
				result["agent_skill"] = skill
				if awaiting { // a first install; later ones change nothing the person has not seen
					fmt.Fprintln(c.ErrOrStderr(), agentSkillNotice)
				}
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
			if awaiting {
				next = "This computer is not signed in to Paperboat; run `pb login` to add it to your account."
			}
			if current {
				_, err = fmt.Fprintf(c.OutOrStdout(), "Paperboat %s is already installed at %s; nothing changed. %s\n", source.Version, installed, next)
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "Installed Paperboat %s at %s. Background update checks: %t. %s\n", source.Version, installed, source.AutomaticUpdates, next)
			return err
		}}
	command.Flags().Bool("json", false, "print installation result as JSON")
	command.Flags().Bool("no-menu-bar", false, "leave out the menu bar app (on by default where a desktop exists); pb install without it adds the app back")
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

// refuseRecipeInstallWithoutRoot is pb pair's recipe preflight, run by pb install too: install.sh installs before it
// pairs, so a recipe install (PB_RECIPE) without root or passwordless sudo got sudo's password errors here and never
// reached pair's clear refusal (L30). Under --json the refusal is also printed in full on stderr, which the
// installer shows: the JSON message is cut at 240 characters.
func refuseRecipeInstallWithoutRoot(c *cobra.Command) error {
	// Without systemd (a container) pb install only places the binary and pb pair skips the preflight.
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
