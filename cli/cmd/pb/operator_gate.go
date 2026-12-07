package main

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
)

// operatorGateExempt lists the top-level commands that work for any account on a computer with a system install:
// they need neither the local daemon nor the enrollment, or they escalate to root themselves. `daemon` holds the
// service entry points that systemd, launchd and the Windows SCM start as root or as the operator, and the machine
// guard that root and the macOS broker account run.
var operatorGateExempt = map[string]bool{
	"version": true, "help": true, "doctor": true, "docs": true, "completion": true,
	"install": true, "uninstall": true, "update": true, "daemon": true,
}

// operatorGateApplies reports whether command needs the operator's daemon or enrollment. Any Hidden or `__*`
// command in the chain is an internal entry point (services, helpers, completion) and is exempt.
func operatorGateApplies(command *cobra.Command) bool {
	top := command
	for current := command; current.HasParent(); current = current.Parent() {
		if current.Hidden || strings.HasPrefix(current.Name(), "__") {
			return false
		}
		top = current
	}
	if !top.HasParent() {
		// A version question needs no daemon and no enrollment. The updater asks a candidate build for it, under sudo
		// from a directory the operator cannot enter, so the candidate must not run itself again as the operator.
		version, err := command.Flags().GetBool("version")
		return err != nil || !version // bare `pb` attaches a terminal
	}
	return !operatorGateExempt[top.Name()]
}

// operatorGateStaysRoot lists the gated commands root runs as itself instead of acting for the operator: the
// system-wide env hook and the service controls change root-owned state.
func operatorGateStaysRoot(command *cobra.Command) bool {
	if system, err := command.Flags().GetBool("system"); err == nil && system && command.Name() == "hook" && command.HasParent() && command.Parent().Name() == "env" {
		return true
	}
	if command.HasParent() && command.Parent().Name() == "service" && command.Parent().Parent() == command.Root() {
		switch command.Name() {
		case "start", "stop", "restart":
			return true
		}
	}
	return false
}

// operatorGateMessage names the operator; "" when this account cannot read who it is (Windows install record).
func operatorGateMessage(operator string) string {
	if operator == "" {
		return "Paperboat on this computer is set up for another account. Ask that account or an administrator."
	}
	return fmt.Sprintf("Paperboat on this computer is set up for the account \"%s\". Ask %s or an administrator.", operator, operator)
}

// earlyOperatorGate resolves the command args name (flags parsed, so --system counts) and applies the gate.
func earlyOperatorGate(args []string) error {
	root := newRootCommand()
	command, rest, err := root.Find(args)
	if err != nil {
		return nil // cobra reports the unknown command; nothing ran
	}
	_ = command.ParseFlags(rest)
	return enforceOperatorGate(command)
}

// operatorGateIsInstall reports `pb install`: open for the first install, but on a computer that already has a
// system install only the operator (who may reinstall) and root/administrators may run it.
func operatorGateIsInstall(command *cobra.Command) bool {
	return command.HasParent() && command.Parent() == command.Root() && command.Name() == "install"
}

// reportOperatorGateRefusal prints the gate's refusal like any command failure: the JSON error envelope on stdout
// with --json, otherwise "pb: <message>" on stderr. It returns the exit code.
func reportOperatorGateRefusal(args []string, err error, stdout, stderr io.Writer) int {
	if jsonArgumentRequested(args) {
		_ = writeCLIJSONError(stdout, err)
		return 1
	}
	var usage usageError
	if errors.As(err, &usage) {
		fmt.Fprintf(stderr, "pb: %s\n", usage.publicMessage)
	} else {
		fmt.Fprintf(stderr, "pb: %v\n", err)
	}
	return 1
}
