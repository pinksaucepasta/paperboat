package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// adminCommands are the top-level commands a root CLI runs as root: they talk to paperboatd's admin socket or
// install, remove or replace Paperboat itself, and never touch user/. `daemon` holds the service entry points the
// service manager starts as root; `service` starts and stops the unit itself.
var adminCommands = map[string]bool{
	"install": true, "uninstall": true, "update": true, "daemon": true, "service": true, "trust": true,
}

// rootBeforeInstall lists the top-level commands besides the admin ones that `sudo pb` may run before Paperboat is
// installed: they write nothing into the caller's home.
var rootBeforeInstall = map[string]bool{"doctor": true, "reset": true, "version": true, "help": true, "completion": true, "docs": true}

// Seams for tests.
var (
	privileged  = statedir.Privileged
	readInstall = statedir.ReadInstall
)

// becomeLoginUserUnlessAdmin makes a root CLI continue as the recorded login user (statedir.BecomeLoginUser) for
// every command but the admin ones, so `sudo pb X` does what `pb X` does and leaves nothing root-owned in user/.
// Before Paperboat is installed there is no login user to become: `sudo pb X` would run as root and write root-owned
// files into the caller's home, so it is refused with the commands to run instead.
func becomeLoginUserUnlessAdmin(args []string) error {
	if !privileged() || staysRoot(args) {
		return nil
	}
	if os.Getenv("SUDO_UID") != "" && os.Getenv("SUDO_UID") != "0" {
		if _, err := readInstall(); errors.Is(err, statedir.ErrNotInstalled) {
			if path, ok := rootBeforeInstallRefused(args); ok {
				return localArgumentError(fmt.Sprintf("Paperboat is not installed on this computer yet, so `sudo pb %s` would run as root. "+
					"Run `pb %s` without sudo, or install first with `sudo pb install`.", path, path))
			}
		}
	}
	if err := refuseOtherElevatedAccount(args); err != nil {
		return err
	}
	return statedir.BecomeLoginUser()
}

// rootBeforeInstallRefused reports the command path of a command root may not run before install.
func rootBeforeInstallRefused(args []string) (string, bool) {
	root := newRootCommand()
	command, rest, err := root.Find(args)
	if err != nil {
		return "", false // cobra reports the unknown command; nothing runs
	}
	_ = command.ParseFlags(rest)
	top := command
	for current := command; current.HasParent() && current.Parent().HasParent(); current = current.Parent() {
		top = current.Parent()
	}
	if command == root {
		if version, _ := command.Flags().GetBool("version"); version {
			return "", false
		}
		return "", true
	}
	if rootBeforeInstall[top.Name()] {
		return "", false
	}
	return strings.TrimPrefix(command.CommandPath(), root.Name()+" "), true
}

// staysRoot reports an admin command (adminCommands, `set --user`, `pair pbr_…`) or an internal entry point
// (a hidden or `__*` command).
func staysRoot(args []string) bool {
	root := newRootCommand()
	command, rest, err := root.Find(args)
	if err != nil {
		return false // cobra reports the unknown command; nothing runs
	}
	_ = command.ParseFlags(rest)
	return adminCommand(command, command.Flags().Args())
}

func adminCommand(command *cobra.Command, args []string) bool {
	top := command
	for current := command; current.HasParent(); current = current.Parent() {
		if current.Name() == "__userdir" {
			return false // the login user's own helper: it must never touch user/ as root
		}
		if current.Hidden || strings.HasPrefix(current.Name(), "__") {
			return true
		}
		top = current
	}
	if !top.HasParent() {
		return false
	}
	switch top.Name() {
	case "set":
		user := command.Flags().Lookup("user")
		return user != nil && user.Changed
	case "pair":
		if strings.HasPrefix(strings.TrimSpace(os.Getenv("PB_RECIPE")), "pbr_") {
			return true
		}
		for _, arg := range args {
			if strings.HasPrefix(arg, "pbr_") {
				return true
			}
		}
		return false
	case "service":
		return !isServicesCommand(command) // pb service publish/ls/rename/unpublish are the account's, not the unit's
	}
	return adminCommands[top.Name()]
}

// reportLoginUserFailure prints why a root CLI could not continue as the login user, like any command failure.
func reportLoginUserFailure(args []string, err error, stdout, stderr io.Writer) int {
	if jsonArgumentRequested(args) {
		_ = writeCLIJSONError(stdout, err)
		return 1
	}
	fmt.Fprintf(stderr, "pb: %v\n", err)
	return 1
}
