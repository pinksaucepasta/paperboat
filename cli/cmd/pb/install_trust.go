package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// Why browser HTTPS is not set up; the clause browserTrustPendingMessage puts after "isn't set up: ".
const (
	trustNotTrusted  = "the certificate isn't trusted yet"
	trustNotApproved = "the certificate prompt wasn't approved, or macOS refused the certificate"
	trustNoScreen    = "macOS asks for approval on the Mac's screen and nobody is signed in there"
	trustNoTerminal  = "there is no terminal here to ask for administrator approval"
	trustNoSudo      = "pb could not start sudo to ask for administrator approval"
)

// trustPromptsAtScreen: on a Mac, trusting the certificate needs a person's approval at the screen, which the
// machine guard's own start never asks for (a headless Mac would get a prompt at every start). Tests replace it.
var trustPromptsAtScreen = runtime.GOOS == "darwin"

// macScreenUser reports whether someone is signed in at the Mac's screen, the only place the prompt can appear.
var macScreenUser = func(ctx context.Context) bool { return machineguard.DarwinConsoleUID(ctx) > 0 }

// askBrowserTrust runs `pb trust` as an administrator, which shows the certificate prompt and prints its own outcome,
// and returns why it could not, or "". sudo asks on the terminal itself (/dev/tty), as pb install's own sudo steps do:
// under `curl | sh` stdin is the script, so adminclient's stdin check would never ask. Its output goes to stderr, since
// under --json stdout carries only the result. Tests replace it.
var askBrowserTrust = func(ctx context.Context, stderr io.Writer) string {
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return trustNoTerminal
	}
	_ = tty.Close()
	self, err := os.Executable()
	if err == nil {
		self, err = filepath.EvalSymlinks(self)
	}
	if err != nil {
		return trustNotTrusted
	}
	fmt.Fprintln(stderr, "Setting up browser HTTPS needs an administrator; asking for permission.")
	command := exec.CommandContext(ctx, "/usr/bin/sudo", "--", self, "trust")
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, stderr, stderr
	err = command.Run()
	if errors.As(err, new(*exec.ExitError)) {
		return trustNotTrusted // sudo or pb trust printed why
	}
	if err != nil {
		return trustNoSudo
	}
	return ""
}

// Read the installed guard's authenticated status after installation or pairing,
// including when a ready guard was reused. Browser trust is separate from service
// readiness and must not turn a committed installation into a failed command.
// ask is set by install, pairing, setup and sign-in (never pb status): on a Mac with trust pending it asks for the
// approval now, as `pb trust` does, instead of only saying how to.
func installedTrustWarnings(ctx context.Context, stderr io.Writer, ask bool) []string {
	status, err := installedGuardStatus(ctx)
	if err != nil || !status.Ready || status.TrustReady {
		return nil
	}
	why := trustNotTrusted
	if ask && trustPromptsAtScreen {
		why = trustNoScreen
		if macScreenUser(ctx) {
			if why = askBrowserTrust(ctx, stderr); why == "" {
				return nil // pb trust printed whether it is set up or was not approved
			}
		}
	}
	return []string{browserTrustPendingMessage(runtime.GOOS, status.DefaultBrowserDomain, why)}
}

// installedGuardStatus asks the installed machine guard for its status (2 s bound).
var installedGuardStatus = func(ctx context.Context) (machineguard.RuntimeStatus, error) {
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	client, err := machineguard.Connect(probe, machineguard.DefaultSocket())
	if err != nil {
		return machineguard.RuntimeStatus{}, err
	}
	defer client.Close()
	return client.Status(probe)
}

// browserTrustPendingMessage is what install, pairing, `pb trust`, `pb status` and `pb doctor` say while browser HTTPS
// is not set up, with why (one of the trust* clauses): install still completes.
func browserTrustPendingMessage(goos, domain, why string) string {
	where := "Browser HTTPS"
	if domain != "" {
		where += " for *." + domain
	}
	retry := "run `pb trust`"
	if goos == "darwin" {
		retry = "run `pb trust` while at this Mac and approve the prompt"
	}
	return where + " isn't set up: " + why + ". Everything else works. To enable it, " + retry + "."
}
