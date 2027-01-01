// Package adminclient is the CLI side of paperboatd's admin socket: it sends one request and turns a role refusal
// into the one escalation the design allows. The CLI never decides who may do what; the
// service does, from kernel credentials. On "needs an administrator" an interactive terminal re-runs the same
// command with sudo (Unix) or a UAC prompt (Windows); otherwise the exact command is printed. Another local
// account gets one sentence naming the login user.
package adminclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
)

// Refusal is a user-facing sentence: the service refused, is not running, or the caller must re-run the command
// another way. The CLI prints Message as it is.
type Refusal struct {
	Message string
	Cause   error
}

func (e *Refusal) Error() string { return e.Message }
func (e *Refusal) Unwrap() error { return e.Cause }

// RerunExit ends the command with the exit code of the elevated re-run, which already printed its own output.
type RerunExit struct{ Code int }

func (e RerunExit) Error() string { return "" }
func (e RerunExit) ExitCode() int { return e.Code }

// OtherAccountMessage is the one refusal any other local account gets.
func OtherAccountMessage(loginUser string) string {
	if loginUser == "" {
		loginUser = "another account"
	}
	change := "pb set --user" // it asks for administrator rights itself
	if runtime.GOOS == "windows" {
		change += " from an elevated terminal"
	}
	return "Paperboat on this computer is used by " + loginUser + ". An administrator can change that with " + change + "."
}

// Escalator re-runs or explains; every field has a production default (Default) and tests replace them.
type Escalator struct {
	Call        func(context.Context, adminapi.Request) (adminapi.Response, error)
	Interactive func() bool
	Executable  func() (string, error)
	Args        []string // the command's own arguments, without the program name
	Rerun       func(ctx context.Context, executable string, args []string) (int, error)
	Stderr      io.Writer
	rerunArgs   []string // for the re-run only, not for the command it prints
	recipe      bool     // the refused request is a recipe bind (Do sets it)
}

// rerunTimeout bounds an elevated re-run, prompt included; the re-run bounds its own work.
const rerunTimeout = time.Hour

var assumeYes bool

// AssumeYes makes a later elevated re-run carry --yes: the person already confirmed in this process.
func AssumeYes() { assumeYes = true }

var rerunArgs []string

// AddRerunArgs gives a later elevated re-run arguments a person would not type, such as this process's environment.
func AddRerunArgs(args ...string) { rerunArgs = append(rerunArgs, args...) }

// Default is the production escalator for this process (os.Args).
func Default() Escalator {
	args := []string(nil)
	if len(os.Args) > 1 {
		args = append(args, os.Args[1:]...)
	}
	if assumeYes && !slices.Contains(args, "--yes") && !slices.Contains(args, "-y") {
		args = append(args, "--yes")
	}
	return Escalator{
		Call:        adminapi.Call,
		Interactive: interactiveTerminal,
		Executable:  os.Executable,
		Args:        args,
		Rerun:       rerunElevated,
		rerunArgs:   rerunArgs,
		Stderr:      os.Stderr,
	}
}

type beforeRerunKey struct{}

// BeforeRerun makes Do run stop before an elevated re-run under ctx: a live progress line would draw over the
// password prompt.
func BeforeRerun(ctx context.Context, stop func()) context.Context {
	return context.WithValue(ctx, beforeRerunKey{}, stop)
}

// Do calls paperboatd. For a role refusal it escalates (see Decide); a service that is not running, or any other
// refusal, comes back as *Refusal with the service's sentence. When the command was re-run elevated, the error is
// RerunExit and the caller must stop and return it.
func Do(ctx context.Context, request adminapi.Request) (adminapi.Response, error) {
	return Default().Do(ctx, request)
}

func (e Escalator) Do(ctx context.Context, request adminapi.Request) (adminapi.Response, error) {
	response, err := e.Call(ctx, request)
	if err == nil {
		return response, nil
	}
	var roleErr *adminapi.RoleError
	if errors.As(err, &roleErr) {
		e.recipe = request.Op == adminapi.OpRecipeBind
		return response, e.escalate(ctx, roleErr)
	}
	if errors.Is(err, adminapi.ErrUnavailable) {
		return response, &Refusal{Message: "The Paperboat service is not running on this computer. Start it with `" + StartCommand + "`.", Cause: err}
	}
	var apiErr *adminapi.Error
	if errors.As(err, &apiErr) {
		return response, &Refusal{Message: sentence(apiErr.Message), Cause: err}
	}
	return response, err
}

// Action is what the CLI does with a role refusal.
type Action int

const (
	ActionOtherAccount Action = iota // print OtherAccountMessage
	ActionRerun                      // re-run elevated now
	ActionPrintCommand               // print the exact elevated command
)

// Decide picks the action for an administrator operation asked by the login user (or anyone): re-run elevated when
// a person can answer a prompt, else print the command. A non-login account asked for a login-user operation -> the
// other-account sentence (an administrator can still run it; the sentence says how to hand the computer over).
func Decide(roleErr *adminapi.RoleError, interactive bool) Action {
	if roleErr.Need != adminapi.RoleAdmin {
		return ActionOtherAccount
	}
	if interactive {
		return ActionRerun
	}
	return ActionPrintCommand
}

func (e Escalator) escalate(ctx context.Context, roleErr *adminapi.RoleError) error {
	// A UAC re-run gets its own console, so its JSON would never reach this caller: print the command instead.
	interactive := e.Interactive != nil && e.Interactive() && !(runtime.GOOS == "windows" && slices.Contains(e.Args, "--json"))
	// A recipe pairing never prompts (the recipe preflight takes root or passwordless sudo), so with
	// no terminal it re-runs through that sudo.
	unattended := !interactive && e.recipe && recipeSudoWithoutPassword(ctx)
	interactive = interactive || unattended
	switch Decide(roleErr, interactive) {
	case ActionOtherAccount:
		return &Refusal{Message: OtherAccountMessage(roleErr.LoginUser), Cause: roleErr}
	case ActionRerun:
		if stop, ok := ctx.Value(beforeRerunKey{}).(func()); ok {
			stop()
		}
		executable, err := e.absExecutable()
		if err != nil {
			return &Refusal{Message: "This needs an administrator, and Paperboat could not find its own program to re-run it.", Cause: errors.Join(roleErr, err)}
		}
		if e.Stderr != nil && !unattended {
			fmt.Fprintln(e.Stderr, "This needs an administrator; asking for permission.")
		}
		// Not the admin call's deadline: a person may take a while at the sudo or UAC prompt. A cancel (Ctrl-C, the
		// terminal closing) still ends the re-run.
		rerunCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rerunTimeout)
		defer cancel()
		defer context.AfterFunc(ctx, func() {
			if errors.Is(ctx.Err(), context.Canceled) {
				cancel()
			}
		})()
		rerun := e.Rerun
		if e.recipe {
			rerun = func(ctx context.Context, executable string, args []string) (int, error) {
				return rerunRecipe(ctx, executable, args, unattended)
			}
		}
		code, err := rerun(rerunCtx, executable, append(slices.Clone(e.Args), e.rerunArgs...))
		if errors.Is(err, exec.ErrNotFound) && runtime.GOOS != "windows" {
			return sudoMissing(executable, e.Args, errors.Join(roleErr, err))
		}
		if err != nil {
			return &Refusal{Message: "This needs an administrator. Run: " + e.command(executable), Cause: errors.Join(roleErr, err)}
		}
		return RerunExit{Code: code}
	default:
		executable, err := e.absExecutable()
		if err != nil {
			executable = "pb"
		}
		if runtime.GOOS != "windows" {
			if _, err := lookPath("sudo"); errors.Is(err, exec.ErrNotFound) {
				return sudoMissing(executable, e.Args, errors.Join(roleErr, err))
			}
		}
		return &Refusal{Message: "This needs an administrator. Run: " + e.command(executable), Cause: roleErr}
	}
}

// command is the elevated command to print; a recipe bind's keeps PB_RECIPE through sudo's environment reset.
func (e Escalator) command(executable string) string {
	if e.recipe && runtime.GOOS != "windows" {
		return strings.Join(append(append([]string{"sudo"}, recipeSudoFlags()...), "--", shellCommand(executable, e.Args)), " ")
	}
	return Command(runtime.GOOS, executable, e.Args)
}

// recipeSudoFlags carry PB_RECIPE into a recipe bind's sudo re-run, which has no token without it (a token given as
// the argument needs nothing). Only the recipe bind: every other re-run keeps sudo's environment reset.
func recipeSudoFlags() []string {
	if strings.TrimSpace(os.Getenv("PB_RECIPE")) != "" {
		return []string{"--preserve-env=PB_RECIPE"}
	}
	return nil
}

// lookPath finds sudo for the re-run and for the printed command; a variable so tests never depend on the host's sudo.
var lookPath = exec.LookPath

// sudoMissing is the refusal on a Unix computer without sudo: the exact command to run as root instead.
func sudoMissing(executable string, args []string, cause error) *Refusal {
	command := shellCommand(executable, args)
	return &Refusal{Message: "This needs an administrator, and sudo is not installed on this computer. Run it as root: su -c " +
		shellQuote(command) + ", or log in as root and run " + command + ".", Cause: cause}
}

func (e Escalator) absExecutable() (string, error) {
	executable, err := e.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(executable); err == nil {
		executable = resolved
	}
	return filepath.Abs(executable)
}

// Command is the exact command to run elevated: `sudo -- /usr/local/bin/pb args...` on Unix (quoted for a POSIX
// shell); on Windows the program and arguments to run from an administrator terminal.
func Command(goos, executable string, args []string) string {
	if goos == "windows" {
		parts := []string{elevation.QuoteArgument(executable)}
		for _, arg := range redacted(args) {
			parts = append(parts, elevation.QuoteArgument(arg))
		}
		return strings.Join(parts, " ") + " (from a terminal opened with Run as administrator)"
	}
	return "sudo -- " + shellCommand(executable, args)
}

// shellCommand is executable and args quoted for a POSIX shell, a pbr_ token replaced.
func shellCommand(executable string, args []string) string {
	parts := []string{shellQuote(executable)}
	for _, arg := range redacted(args) {
		parts = append(parts, shellQuote(arg))
	}
	return strings.Join(parts, " ")
}

func redacted(args []string) []string {
	args = slices.Clone(args)
	for i, arg := range args {
		if strings.HasPrefix(arg, "pbr_") {
			args[i] = "<your pbr_ token>" // a printed secret lands in scrollback and logs
		}
	}
	return args
}

func shellQuote(value string) string {
	if value != "" && strings.IndexFunc(value, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./=:@,+", r))
	}) < 0 {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// StartCommand starts Paperboat when its service is not running: it also starts a unit an
// administrator stopped and, in a container without systemd, Paperboat itself.
const StartCommand = "pb daemon start"

func sentence(message string) string {
	message = strings.TrimSpace(message)
	if message == "" {
		return "The Paperboat service refused the request."
	}
	first, size := utf8.DecodeRuneInString(message)
	message = string(unicode.ToUpper(first)) + message[size:]
	if !strings.HasSuffix(message, ".") {
		message += "."
	}
	return message
}

// interactiveTerminal: a person here can answer the elevation prompt. On Windows that also needs a visible window
// station: over SSH or in a scheduled task the UAC prompt never appears, and the re-run would wait up to rerunTimeout
// for an answer nobody can give, so the exact command to run from an administrator terminal is printed instead.
func interactiveTerminal() bool { return terminalAttached() && promptAvailable() }

var terminalAttached = func() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd()))
}

// RunElevated runs pb with args as an administrator (sudo, or UAC) when a person can answer the prompt and returns
// nil once that run succeeded, so the caller continues; otherwise a *Refusal names the exact command. A failed run
// already printed its error and comes back as RerunExit.
func RunElevated(ctx context.Context, args []string) error {
	e := Default()
	e.Args = args
	err := e.escalate(ctx, &adminapi.RoleError{Need: adminapi.RoleAdmin, Message: "this needs an administrator"})
	var rerun RerunExit
	if errors.As(err, &rerun) && rerun.Code == 0 {
		return nil
	}
	return err
}

// RequireAdmin escalates as for a role_required(admin) answer when there was no service to ask (uninstall with
// paperboatd down): re-run elevated when interactive, else a *Refusal naming the exact command.
func RequireAdmin(ctx context.Context) error {
	return Default().escalate(ctx, &adminapi.RoleError{Need: adminapi.RoleAdmin, Message: "this needs an administrator"})
}
