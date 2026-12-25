package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

// adminCommand is `pbh admin link` and `pbh admin machine`: who can run it owns the server's machine, so it asks for nothing else.
func adminCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "machine" {
		return adminMachine(ctx, args, out)
	}
	if len(args) == 0 || args[0] != "link" {
		return usage("use pbh admin link or pbh admin machine")
	}
	fs := flag.NewFlagSet("admin link", flag.ContinueOnError)
	email := fs.String("email", "", "the admin's address (default: PAPERBOAT_OPERATOR_EMAIL)")
	reset := fs.Bool("reset-second-factor", false, "also remove the admin's second factor; they set up a new one")
	dir := fs.String("state-dir", defaultState, "installation state directory")
	if done, err := parseFlags(fs, args[1:], out); done {
		return err
	}
	if fs.NArg() != 0 {
		return usage("unexpected arguments")
	}
	if *email != "" && !containers.ValidEmail(*email) {
		return usage("--email must be a plain address such as you@example.com")
	}
	if os.Geteuid() != 0 && *dir == defaultState {
		return elevated(ctx, append([]string{"admin"}, args...), out)
	}
	if !containers.ServerInstalled(*dir) {
		return commandError("the server does not run on this machine; run pbh admin link where it does")
	}
	if err := containers.AdminLink(ctx, *dir, *email, *reset, out, os.Stderr); err != nil {
		return withMessage("the server gave no link; its reason stands above, otherwise look at pbh status", err)
	}
	return nil
}

// adminMachine prints what "Add a machine" in the admin panel gives, for an admin panel that is not there yet.
func adminMachine(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("admin machine", flag.ContinueOnError)
	dir := fs.String("state-dir", defaultState, "installation state directory")
	if done, err := parseFlags(fs, args[1:], out); done {
		return err
	}
	if fs.NArg() != 1 {
		return usage("name what the new machine runs, for example pbh admin machine console,admin")
	}
	for _, part := range strings.Split(fs.Arg(0), ",") {
		if !slices.Contains([]string{"console", "admin", "watcher"}, part) {
			return usage("a machine is added for console, admin or watcher, separated by commas")
		}
	}
	if os.Geteuid() != 0 && *dir == defaultState {
		return elevated(ctx, append([]string{"admin"}, args...), out)
	}
	if !containers.ServerInstalled(*dir) {
		return commandError("the server does not run on this machine; run pbh admin machine where it does")
	}
	var command strings.Builder
	if err := containers.MachineCommand(ctx, *dir, fs.Arg(0), &command, os.Stderr); err != nil {
		return withMessage("the server gave no command; its reason stands above, otherwise look at pbh status", err)
	}
	fmt.Fprintf(out, "Run this command on the machine. It works once, for one hour.\n\n%s", command.String())
	return nil
}
