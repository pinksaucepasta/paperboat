package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// usageExitCode is what a mistyped command line exits with, as pb does.
const usageExitCode = 2

// servedError is a server install that failed after the new server took every request (its post-deployment
// migrations or HTTPS did not finish): nothing is rolled back, and pbh exits servedExitCode so pbh update and
// deploy/release.py do not roll back either; the previous server may not read the schema.
type servedError struct{ error }

func (e servedError) Unwrap() error { return e.error }

const servedExitCode = 4

// skewRefusal is pbh declining to run a server older than a post-deployment migration that ran, without a passing
// schema-skew check: nothing changed. pbh exits skewRefusedExitCode, so deploy/gated-deploy.py keeps the new server
// and asks for a roll-forward instead of reporting a failed rollback.
type skewRefusal struct{ commandError }

func (e skewRefusal) Unwrap() error { return e.commandError }

const skewRefusedExitCode = 3

// errServed is installRelease's error when the install it ran exited servedExitCode.
var errServed = errors.New("the new server serves every request")

// debug (--debug on any command, or PAPERBOAT_DEBUG=1 in the settings file for the service) prints the structured
// diagnostic record on a command run by hand.
var debug bool

const noTelemetryFlag = "--no-telemetry"

// takeFlag takes a flag every command has out of a command line, wherever it stands.
func takeFlag(args []string, name string) (rest []string, found bool) {
	rest = slices.DeleteFunc(slices.Clone(args), func(arg string) bool { return arg == name })
	return rest, len(rest) != len(args)
}

// usageError is a command line pbh cannot act on: the operator's typo, not a service failure. It is printed as it
// stands and never reported.
type usageError struct{ message commandError }

func (e usageError) Error() string { return e.message.Error() }
func (e usageError) Unwrap() error { return e.message }

func usage(message string) error { return usageError{commandError(message)} }

// parseFlags parses a command's flags. done means the command stops here: --help was printed, or err says what is
// wrong with the command line.
func parseFlags(fs *flag.FlagSet, args []string, out io.Writer) (done bool, err error) {
	fs.SetOutput(io.Discard)
	err = fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		printHelp(out, fs.Name(), fs)
		return true, nil
	}
	if err != nil {
		message := err.Error()
		if name, ok := strings.CutPrefix(message, "flag provided but not defined: -"); ok {
			message = "unknown flag --" + name
		}
		return true, usage(fmt.Sprintf("%s: %s; run pbh %s --help", fs.Name(), message, fs.Name()))
	}
	return false, nil
}

// serviceCommand reports whether systemd runs this command, so its stderr is the journal: the log that keeps the
// structured diagnostic records. Every other command writes to the operator's terminal.
func serviceCommand(args []string) bool {
	return len(args) > 0 && (args[0] == "serve" || args[0] == "update-apply" || args[0] == "update-settle")
}

// elevatedExit is the exit status of pbh re-run with sudo. That process (or sudo) already said what happened.
type elevatedExit int

func (e elevatedExit) Error() string {
	return fmt.Sprintf("elevated pbh exited with status %d", int(e))
}

func elevated(ctx context.Context, args []string, out io.Writer) error {
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	command := append([]string{binary}, args...)
	if debug {
		command = append(command, "--debug")
	}
	if noTelemetry {
		command = append(command, noTelemetryFlag)
	}
	cmd := exec.CommandContext(ctx, "sudo", command...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = out
	cmd.Stderr = os.Stderr
	err = cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() > 0 {
		return elevatedExit(exit.ExitCode())
	}
	return err
}
