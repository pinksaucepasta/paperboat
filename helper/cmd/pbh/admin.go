package main

import (
	"context"
	"flag"
	"io"
	"os"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

// adminCommand is `pbh admin link`: who can run it owns the server's machine, so it asks for nothing else.
func adminCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "link" {
		return usage("use pbh admin link")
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
