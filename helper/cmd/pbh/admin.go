package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/spf13/cobra"
)

func adminCommandC() *cobra.Command {
	command := &cobra.Command{
		Use:   "admin",
		Short: "Print an admin panel link or a machine install command",
		Long: `Print a one-time link into the admin panel (pbh admin link), for the first admin or one who is
locked out, or print the install command that adds another machine (pbh admin machine). Both
work once and expire after an hour, and both need root on the server's machine.`,
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return usage("use pbh admin link or pbh admin machine")
		},
	}
	link := &cobra.Command{
		Use:   "link",
		Short: "Print a one-time link into the admin panel, for the first or a locked-out admin",
		Long: `Print a one-time link into the admin panel: for the first admin while there is none, otherwise for an admin who is
locked out. It works once, for one hour. With the error tracker on this machine it also prints the link to choose a password there,
which works once, for three days. Run it on the machine of the server; where only the error tracker runs, it prints that link alone. Needs root (it re-runs itself with sudo).`,
		Args: noArgsUsage("unexpected arguments"),
		RunE: func(cmd *cobra.Command, args []string) error {
			email, _ := cmd.Flags().GetString("email")
			reset, _ := cmd.Flags().GetBool("reset-second-factor")
			dir, _ := cmd.Flags().GetString("state-dir")
			return adminLink(cmd.Context(), adminLinkOptions{email: email, resetSecondFactor: reset, dir: dir}, cmd.OutOrStdout())
		},
	}
	link.Flags().String("email", "", "the admin's address, such as you@example.test (default: PAPERBOAT_OPERATOR_EMAIL)")
	link.Flags().Bool("reset-second-factor", false, "also remove the admin's second factor; they set up a new one")
	link.Flags().String("state-dir", defaultState, "installation state directory")

	machine := &cobra.Command{
		Use:   "machine <parts>",
		Short: "Print the install command for the machine of the console, admin panel or watcher",
		Long: `Print the command that adds another machine for the console, the admin panel or the watcher, as "Add server" in the
admin panel does: for when the admin panel itself goes there. It works once, for one hour. Run it on the machine of the server.
Needs root (it re-runs itself with sudo).`,
		Example: "  pbh admin machine console,admin",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 {
				return usage("name what the new machine runs, for example pbh admin machine console,admin")
			}
			for _, part := range strings.Split(args[0], ",") {
				if !slices.Contains([]string{"console", "admin", "watcher"}, part) {
					return usage("a machine is added for console, admin or watcher, separated by commas")
				}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, _ := cmd.Flags().GetString("state-dir")
			return adminMachine(cmd.Context(), dir, args[0], cmd.OutOrStdout())
		},
	}
	machine.Flags().String("state-dir", defaultState, "installation state directory")
	command.AddCommand(link, machine)
	return command
}

type adminLinkOptions struct {
	email             string
	resetSecondFactor bool
	dir               string
}

func trackerLink(ctx context.Context, dir string, out io.Writer) error {
	link, email, err := containers.TrackerLink(ctx, dir)
	if err == nil {
		fmt.Fprintf(out, "\nThe error tracker is separate. Sign in there with %s, after you chose a password here:\n%s\n", email, link)
	}
	return err
}

// adminLink is `pbh admin link`: who can run it owns the server's machine, so it asks for nothing else.
func adminLink(ctx context.Context, o adminLinkOptions, out io.Writer) error {
	if o.email != "" && !containers.ValidEmail(o.email) {
		return usage("--email must be a plain address such as you@example.test")
	}
	if os.Geteuid() != 0 && o.dir == defaultState {
		return elevatedHere(ctx, out)
	}
	if !containers.ServerInstalled(o.dir) {
		if c, err := containers.LoadProxyConfig(o.dir); err == nil && c.Tracker != "" {
			return trackerLink(ctx, o.dir, out)
		}
		return commandError("the server does not run on this machine; run pbh admin link where it does")
	}
	if err := containers.AdminLink(ctx, o.dir, o.email, o.resetSecondFactor, out, os.Stderr); err != nil {
		return withMessage("the server gave no link; see its reason above, or run pbh status", err)
	}
	if c, err := containers.LoadServerConfig(o.dir); err == nil && c.Tracker != "" {
		if err := trackerLink(ctx, o.dir, out); err != nil {
			fmt.Fprintf(out, "\nThe error tracker is separate. No link for it: %v.\n", err)
		}
	}
	return nil
}

// adminMachine prints what "Add server" in the admin panel gives, for an admin panel that is not there yet.
func adminMachine(ctx context.Context, dir, parts string, out io.Writer) error {
	if os.Geteuid() != 0 && dir == defaultState {
		return elevatedHere(ctx, out)
	}
	if !containers.ServerInstalled(dir) {
		return commandError("the server does not run on this machine; run pbh admin machine where it does")
	}
	var command strings.Builder
	if err := containers.MachineCommand(ctx, dir, parts, &command, os.Stderr); err != nil {
		return withMessage("the server gave no command; see its reason above, or run pbh status", err)
	}
	fmt.Fprintf(out, "Run this command on the machine. It works once, for one hour.\n\n%s", command.String())
	return nil
}
