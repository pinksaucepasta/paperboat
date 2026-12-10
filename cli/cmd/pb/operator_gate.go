package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// operatorGateExempt lists the top-level commands any account may run on a computer with a system install: they
// need neither the login user's state nor its daemon, or they escalate to an administrator themselves. `pb daemon`
// is gated: the service manager starts it as root/SYSTEM, and another account would run its own user-mode instance;
// its hidden `__*` entry points stay open.
var operatorGateExempt = map[string]bool{
	"version": true, "help": true, "doctor": true, "completion": true,
	"install": true, "uninstall": true, "update": true,
}

// operatorSystemBase is the system install's state directory (statedir.SystemBase: PAPERBOAT_USER_MODE cannot move
// it); a seam for tests.
var operatorSystemBase = statedir.SystemBase

// operatorGateApplies reports whether command needs the login user's state or daemon. Any Hidden or `__*` command
// in the chain is an internal entry point (services, helpers, completion) and is exempt.
func operatorGateApplies(command *cobra.Command) bool {
	top := command
	for current := command; current.HasParent(); current = current.Parent() {
		if current.Hidden || strings.HasPrefix(current.Name(), "__") {
			return false
		}
		top = current
	}
	if !top.HasParent() {
		// The updater asks a candidate build for its version; bare `pb` attaches a terminal.
		version, err := command.Flags().GetBool("version")
		return err != nil || !version
	}
	return !operatorGateExempt[top.Name()]
}

// enforceOperatorGate runs first in main, before any sign-in, server call, file write or daemon dial: on a computer
// with a system install only its login user and an administrator (root, an elevated token) use Paperboat. Any other
// account is refused by name, whatever --config it passes. An install whose login user cannot be proven refuses
// everyone but administrators and the exempt commands that repair or remove it. `pb install` stays open for the
// first install and the login user's reinstall; another account is refused before it asks for sudo.
func enforceOperatorGate(args []string) error {
	if privileged() {
		return nil // root continues as the login user (becomeLoginUserUnlessAdmin); admin commands stay root
	}
	root := newRootCommand()
	root.InitDefaultHelpCmd() // cobra adds `help` and --help only when it executes
	command, rest, err := root.Find(args)
	if err != nil {
		return nil // cobra reports the unknown command; nothing runs
	}
	command.InitDefaultHelpFlag()
	_ = command.ParseFlags(rest)
	if help, _ := command.Flags().GetBool("help"); help {
		return nil
	}
	gated := operatorGateApplies(command)
	if !gated && !(command.Parent() == command.Root() && command.Name() == "install") {
		return nil
	}
	self, operator, err := installedOperator()
	switch {
	case errors.Is(err, statedir.ErrNotInstalled), err == nil && self:
		return nil
	case err != nil && !gated:
		return nil // `pb install` repairs an install it cannot read
	case err != nil:
		return localArgumentError(fmt.Sprintf("Paperboat could not check which account this computer's install is for (%v). "+
			"Run pb doctor; to start over, run pb uninstall, then pb install.", err))
	}
	return localArgumentError(adminclient.OtherAccountMessage(operator))
}
