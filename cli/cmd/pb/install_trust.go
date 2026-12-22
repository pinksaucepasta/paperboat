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
	trustOverSSH     = "this is an SSH session, and macOS shows the certificate prompt only on the Mac's screen"
	trustNoTerminal  = "there is no terminal here to ask for administrator approval"
	trustNoSudo      = "pb could not start sudo to ask for administrator approval"
)

// trustPromptsAtScreen: on a Mac, trusting the certificate needs a person's approval at the screen, which the
// machine guard's own start never asks for (a headless Mac would get a prompt at every start). Tests replace it.
var trustPromptsAtScreen = runtime.GOOS == "darwin"

// macScreenUser reports whether someone is signed in at the Mac's screen, the only place the prompt can appear.
var macScreenUser = func(ctx context.Context) bool { return machineguard.DarwinConsoleUID(ctx) > 0 }

// macPromptBlocked is why nobody can answer the certificate prompt now, or "". macOS shows it only on the Mac's
// screen (the service raises it there with launchctl asuser), so a session over SSH would wait 2 minutes for a dialog
// nobody here sees. SSH is read from the environment, as Tailscale's isSSHOverTailscale does (cli/ssh_unix.go);
// shortcut: a pb started with sudo has lost those variables, so install and pb trust check before they escalate.
func macPromptBlocked(ctx context.Context) string {
	if os.Getenv("SSH_CLIENT") != "" || os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return trustOverSSH
	}
	if !macScreenUser(ctx) {
		return trustNoScreen
	}
	return ""
}

// sudoTerminal reports whether sudo can ask for a password here: it reads /dev/tty itself, so under `curl | sh` (stdin is
// the script) it still asks. runSudo runs the elevated command. Tests replace both.
var (
	sudoTerminal = func() bool {
		tty, err := os.Open("/dev/tty")
		if err == nil {
			_ = tty.Close()
		}
		return err == nil
	}
	runSudo = func(command *exec.Cmd) error { return command.Run() }
)

// askBrowserTrust runs `pb trust` as an administrator, which shows the certificate prompt and prints its own outcome,
// and returns why it could not, or "". Its output goes to stderr, since under --json stdout carries only the result.
func askBrowserTrust(ctx context.Context, stderr io.Writer) string {
	if !sudoTerminal() {
		return trustNoTerminal
	}
	self, err := os.Executable()
	if err == nil {
		self, err = filepath.EvalSymlinks(self)
	}
	if err != nil {
		return trustNotTrusted
	}
	fmt.Fprintln(stderr, "Setting up browser HTTPS needs an administrator; asking for permission.")
	// other-os: macOS only (trustPromptsAtScreen); sudo runs in the person's own terminal.
	command := exec.CommandContext(ctx, "/usr/bin/sudo", "--", self, "trust")
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, stderr, stderr
	err = runSudo(command)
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
	if !ask && status.CABundle != "" {
		return nil // nothing is pending: pairing said it once, and pb trust and pb doctor say it again
	}
	why := trustNotTrusted
	if ask && trustPromptsAtScreen {
		if why = macPromptBlocked(ctx); why == "" {
			if why = askBrowserTrust(ctx, stderr); why == "" {
				return nil // pb trust printed whether it is set up or was not approved
			}
		}
	}
	return []string{trustPendingMessage(status, why)}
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

// trustPendingMessage is browserTrustPendingMessage for the running guard: one without root (a container run with --user)
// can never change the system's certificate list, so no retry helps, and it says what does.
func trustPendingMessage(status machineguard.RuntimeStatus, why string) string {
	if status.CABundle == "" {
		return browserTrustPendingMessage(runtime.GOOS, status.DefaultBrowserDomain, why)
	}
	return "HTTPS for *." + status.DefaultBrowserDomain + " works in terminals and commands Paperboat starts. Only root can change this container's certificate list, so for its other programs set SSL_CERT_FILE=" + status.CABundle + "."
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
