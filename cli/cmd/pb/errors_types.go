package main

import (
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"runtime"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/cli/internal/preferences"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"github.com/spf13/cobra"
)

type exitCodeError struct{ code int }

func (e exitCodeError) Error() string { return "" }

func (e exitCodeError) ExitCode() int { return e.code }

// The command already wrote its structured result; retain the failure for the
// invocation owner without writing a second JSON document or losing its cause.
type presentedCommandFailure struct{ cause error }

func (e presentedCommandFailure) Error() string { return "command did not finish" }

func (e presentedCommandFailure) Unwrap() error { return e.cause }

func (e presentedCommandFailure) ExitCode() int {
	if classifyCommandFailure(e.cause).kind == commandCanceled {
		return 130
	}
	return 1
}

// execCommandFailure retains the actual cause after the exec-event owner has
// presented its result. The reserved code describes the command wire outcome.
type execCommandFailure struct {
	cause     error
	code      int
	presented bool
}

func (execCommandFailure) Error() string {
	return "Remote execution did not finish. Check the machine connection and retry; the remote outcome may be unknown."
}

func (e execCommandFailure) Unwrap() error { return e.cause }

func (e execCommandFailure) ExitCode() int { return e.code }

// preferenceLoadFailure is a preferences file that could not be used; path names it when it was resolved.
type preferenceLoadFailure struct {
	path  string
	cause error
}

func (e preferenceLoadFailure) Error() string {
	if e.path == "" {
		return "Local command preferences could not be loaded. Retry with --no-customization or run `pb config customize reset`."
	}
	var usage usageError
	if errors.Is(e.cause, preferences.ErrInvalid) || errors.As(e.cause, &usage) {
		return "Local command preferences in " + e.path + " are invalid. Run `pb config customize reset` or remove the file, or retry with --no-customization."
	}
	return "Local command preferences in " + e.path + " could not be read. Make the file readable by this account or remove it, or retry with --no-customization."
}

func (e preferenceLoadFailure) Unwrap() error { return e.cause }

// asPreferenceLoadFailure is preparePreferences' error as the preferenceLoadFailure the user sees.
func asPreferenceLoadFailure(err error) preferenceLoadFailure {
	if failure, ok := err.(preferenceLoadFailure); ok {
		return failure
	}
	return preferenceLoadFailure{cause: err}
}

type usageError struct {
	err           error
	publicMessage string
	// refusal marks a state the user fixes, not wrong arguments, so the command help is not printed.
	refusal bool
}

func (e usageError) Error() string {
	if e.publicMessage != "" {
		return e.publicMessage
	}
	return "The command arguments are invalid. Run `pb COMMAND --help` and retry."
}

func (e usageError) Unwrap() error { return e.err }

func (e usageError) Is(target error) bool { return target == errUsage }

// printsUsage reports whether a usage failure is wrong arguments, so the command help helps.
func printsUsage(err error) bool {
	var misuse usageError
	return !errors.As(err, &misuse) || !misuse.refusal
}

type uninstallCleanupError struct{ err error }

func (e uninstallCleanupError) Error() string {
	steps := uninstallFailureStepNames(e.err)
	if len(steps) == 0 {
		return "Paperboat local removal was incomplete. Retry `pb uninstall`."
	}
	return "Paperboat local removal was incomplete after attempting every step. Failed: " + strings.Join(steps, ", ") + "." + purgeIncompleteDetail(e.err) + uninstallRetryHint(e.err, steps)
}

// uninstallRetryHint: when the system runtime was not removed, user state is kept for the retry (on macOS and Linux it
// needs root, which pb uninstall asks for itself).
func uninstallRetryHint(err error, steps []string) string {
	var sudoNeeded *hostruntimecmd.AdministratorRequiredError
	if errors.As(err, &sudoNeeded) {
		return "" // its own text says how to get the rights (sudo may not even be installed)
	}
	var unreadable *hostinstall.InstallRecordUnreadableError
	if errors.As(err, &unreadable) {
		return " Uninstall stopped: " + unreadable.Error() + "." // a plain retry fails the same way; it says the way out
	}
	var home *hostinstall.HomeCleanupError
	if errors.As(err, &home) {
		return " Paperboat could not clean up the login user's home, and another uninstall cannot either. By hand: " + home.ByHand + "."
	}
	if runtime.GOOS != "windows" && slices.Contains(steps, uninstallSystemRuntimeStep) {
		return " Run `pb uninstall` to finish removing Paperboat."
	}
	return " Retry `pb uninstall`."
}

// purgeIncompleteDetail names why a removal stopped and the file a local removal could not delete, so a failed
// removal says exactly what is left and why.
func purgeIncompleteDetail(err error) string {
	detail := ""
	var needed *localdaemon.AdministratorRequiredError
	if errors.As(err, &needed) {
		detail += " " + needed.Error()
	}
	var sudoNeeded *hostruntimecmd.AdministratorRequiredError
	if errors.As(err, &sudoNeeded) {
		detail += " " + sudoNeeded.Error() + "."
	}
	var pathErr *fs.PathError
	var helperCopy uninstallHelperCopyFailure
	if errors.As(err, &helperCopy) {
		detail += " " + helperCopy.Error()
		if errors.As(helperCopy.err, &pathErr) {
			detail += " (" + pathErr.Op + " " + pathErr.Path + ": " + pathErr.Err.Error() + ")"
		}
		detail += "."
	} else if errors.As(err, &pathErr) && pathErr.Path != "" {
		if pathErr.Op == "remove" || pathErr.Op == "unlinkat" {
			detail += " Could not remove " + pathErr.Path + ": " + pathErr.Err.Error() + "."
		} else { // a read or an open: nothing was being removed there
			detail += " Could not " + pathErr.Op + " " + pathErr.Path + ": " + pathErr.Err.Error() + "."
		}
	}
	var guard guardPurgeFailure
	if errors.As(err, &guard) {
		detail += " The machine guard cleanup did not finish: its state was kept so the retry can finish it, and nothing else was removed."
	}
	return detail
}

func (e uninstallCleanupError) Unwrap() error { return e.err }

// uninstallHelperCopyFailure is the Windows cleanup helper's copy of pb.exe that could not be made (a read, not a
// removal): its own words, never "Could not remove".
type uninstallHelperCopyFailure struct{ err error }

func (uninstallHelperCopyFailure) Error() string {
	return "Could not copy pb.exe for the cleanup helper"
}

func (e uninstallHelperCopyFailure) Unwrap() error { return e.err }

type uninstallStepFailure struct {
	name string
	err  error
}

func (e uninstallStepFailure) Error() string { return e.name + ": Paperboat cleanup step failed" }

func (e uninstallStepFailure) Unwrap() error { return e.err }

func uninstallFailureStepNames(err error) []string {
	allowed := map[string]bool{"resolve Paperboat Inbox preservation": true, "stop local daemon": true, "remove managed OpenSSH configuration": true, "remove managed SSH public identity": true, "remove system Paperboat runtime": true, "remove installed Paperboat product": true, "remove user Paperboat state": true}
	seen := make(map[string]bool)
	var names []string
	remaining := []error{err}
	for count := 0; len(remaining) > 0 && count < 32; count++ {
		current := remaining[0]
		remaining = remaining[1:]
		if current == nil {
			continue
		}
		value := reflect.ValueOf(current)
		if value.Kind() == reflect.Pointer && value.IsNil() {
			continue
		}
		if failure, ok := current.(uninstallStepFailure); ok {
			if allowed[failure.name] && !seen[failure.name] {
				seen[failure.name] = true
				names = append(names, failure.name)
			}
			continue
		}
		if joined, ok := current.(interface{ Unwrap() []error }); ok {
			children := joined.Unwrap()
			if len(children) <= 32-len(remaining) {
				remaining = append(remaining, children...)
			}
		} else if unary, ok := current.(interface{ Unwrap() error }); ok {
			remaining = append(remaining, unary.Unwrap())
		}
	}
	return names
}

func invocationError(err error) error {
	if err == nil {
		return nil
	}
	if public := (usageError{}); errors.As(err, &public) {
		return err // already a command-owned usage error: its public message stays
	}
	return usageError{err: err}
}

// localArgumentError exposes only command-owned constraint text, never user values
// or errors returned by a provider. Other invocation errors remain redacted.
func localArgumentError(message string) error {
	return usageError{err: errors.New(message), publicMessage: message}
}

func commandArgs(args cobra.PositionalArgs) cobra.PositionalArgs {
	return func(command *cobra.Command, values []string) error {
		err := args(command, values)
		if err != nil && !errors.As(err, new(usageError)) {
			if missing := missingOperand(command, values); missing != nil {
				return missing
			}
		}
		return commandInvocationError(command, err)
	}
}

var (
	optionalOperand = lazyre.New(`\[[^\[\]]*\]`)
	requiredOperand = lazyre.New(`(-\S+ )?(<[^>]+>)`)
)

// missingOperand names the first argument the command's usage line requires and values leaves out, with an example
// from its help; nil when none is missing. It never echoes what was typed.
func missingOperand(command *cobra.Command, values []string) error {
	use := command.Use
	for optionalOperand.MatchString(use) {
		use = optionalOperand.ReplaceAllString(use, "")
	}
	var operands []string
	for _, match := range requiredOperand.FindAllStringSubmatch(use, -1) {
		if match[1] == "" || match[1] == "-- " { // not the value of a flag
			operands = append(operands, match[2])
		}
	}
	if len(values) >= len(operands) {
		return nil
	}
	return localArgumentError(fmt.Sprintf("%s needs %s.", command.CommandPath(), operands[len(values)]) + commandExample(command))
}

// commandExample is the first example with an argument from the command's help. Error texts take examples from there:
// a word written in one, such as a machine name, would count as safe to keep in error reports (tools/error-words.py).
func commandExample(command *cobra.Command) string {
	path := command.CommandPath()
	for _, line := range strings.Split(command.Example, "\n") {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, path+" ") {
			return " For example: `" + line + "`"
		}
	}
	return fmt.Sprintf(" Run `%s --help` for its form.", path)
}

var (
	cobraUnknownFlag      = lazyre.New(`^unknown flag: --([a-z][a-z0-9-]{0,39})$`)
	cobraUnknownShorthand = lazyre.New(`^unknown shorthand flag: '([A-Za-z0-9])' in -`)
	cobraNeedsValue       = lazyre.New(`^flag needs an argument: (?:(--[A-Za-z0-9][A-Za-z0-9_-]*)|'([A-Za-z0-9])' in -)`)
	cobraInvalidValue     = lazyre.New(`^invalid argument ".*" for "(?:-[A-Za-z0-9], )?(--[A-Za-z0-9][A-Za-z0-9_-]*)" flag`)
	// A subcommand or flag name is a short lowercase word: tokens (pbat_…, pbr_…), keys and mixed-case or long values
	// never match.
	cobraUnknownCommand = lazyre.New(`^unknown command "([a-z][a-z0-9-]{0,23})" for "`)
)

// subcommandLike reports whether word can be echoed as a mistyped subcommand or flag name: also at most 5 digits, so
// a short numeric or hex secret pasted there is not.
func subcommandLike(word string) bool {
	digits := 0
	for _, r := range word {
		if r >= '0' && r <= '9' {
			digits++
		}
	}
	return digits <= 5
}

// commandInvocationError is invocationError that names what failed (P-04): an unknown flag, a flag missing its value
// or holding an invalid one (the flag's name only, never the value), or an unknown subcommand word of a command group.
// A positional argument of a command that takes none is not echoed: it may be a value, such as a pasted token.
func commandInvocationError(command *cobra.Command, err error) error {
	if err == nil {
		return nil
	}
	if public := (usageError{}); errors.As(err, &public) || command == nil {
		return invocationError(err)
	}
	path := command.CommandPath()
	help := fmt.Sprintf("Run `%s --help` to list them.", path)
	first, _, _ := strings.Cut(err.Error(), "\n")
	var message string
	if match := cobraUnknownFlag.FindStringSubmatch(first); match != nil && subcommandLike(match[1]) {
		message = fmt.Sprintf("--%s is not a flag of %s. %s", match[1], path, help)
	} else if match := cobraUnknownShorthand.FindStringSubmatch(first); match != nil {
		message = fmt.Sprintf("-%s is not a flag of %s. %s", match[1], path, help)
	} else if match := cobraNeedsValue.FindStringSubmatch(first); match != nil {
		flag := match[1]
		if flag == "" {
			flag = "-" + match[2]
		}
		message = fmt.Sprintf("%s needs a value. Run `%s --help` for its form.", flag, path)
	} else if match := cobraInvalidValue.FindStringSubmatch(first); match != nil {
		message = fmt.Sprintf("The value of %s is not valid. Run `%s --help` for its form.", match[1], path)
	} else if match := cobraUnknownCommand.FindStringSubmatch(first); match != nil && command.HasAvailableSubCommands() && subcommandLike(match[1]) {
		message = fmt.Sprintf("%s is not a command of %s. Run `%s --help` to list them.", match[1], path, path)
	}
	if message == "" {
		return invocationError(err)
	}
	return usageError{err: err, publicMessage: message}
}

func terminalArgs(minimum int) cobra.PositionalArgs {
	return func(_ *cobra.Command, values []string) error {
		if len(values) < minimum || len(values) > 2 {
			return fmt.Errorf("accepts between %d and 2 arg(s), received %d", minimum, len(values))
		}
		if len(values) == 2 && values[1] != "new" {
			return fmt.Errorf("second argument must be `new`")
		}
		return nil
	}
}
