package main

import (
	"context"
	"flag"
	"io"
	"os"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

// maintenanceCommand is `pbh maintenance on|off|status`: the server program does it, also when no server runs.
func maintenanceCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "on" && args[0] != "off" && args[0] != "status" && args[0] != "--help" && args[0] != "-h" {
		return usage("use pbh maintenance on, off or status")
	}
	fs := flag.NewFlagSet("maintenance", flag.ContinueOnError)
	text := fs.String("text", "", "with on: what people read, at most 500 characters")
	until := fs.String("until", "", "with on: when you expect it to be over, a duration such as 2h or a time such as 2026-05-01T18:00:00Z")
	dir := fs.String("state-dir", defaultState, "installation state directory")
	rest := args[1:]
	if args[0][0] == '-' {
		rest = args
	}
	if done, err := parseFlags(fs, rest, out); done {
		return err
	}
	if fs.NArg() != 0 || args[0] != "on" && *text+*until != "" {
		return usage("use pbh maintenance on [--text TEXT] [--until 2h], off or status")
	}
	if os.Geteuid() != 0 && *dir == defaultState {
		return elevated(ctx, append([]string{"maintenance"}, args...), out)
	}
	if !containers.ServerInstalled(*dir) {
		return commandError("the server does not run on this machine; run pbh maintenance where it does")
	}
	command := []string{args[0]}
	if *text != "" {
		command = append(command, "-text", *text)
	}
	if *until != "" {
		command = append(command, "-until", *until)
	}
	if err := containers.Maintenance(ctx, *dir, command, out, os.Stderr); err != nil {
		return withMessage("the server program did not do it; its reason stands above", err)
	}
	return nil
}
