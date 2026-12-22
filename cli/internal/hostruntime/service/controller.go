package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/cli/internal/processlaunch"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

type Runner interface {
	Run(context.Context, string, ...string) error
}

type OutputRunner interface {
	Runner
	Output(context.Context, string, ...string) (string, error)
}

type ExecRunner struct {
	Environment []string
}

func (runner ExecRunner) Run(ctx context.Context, name string, arguments ...string) error {
	_, err := runner.Output(ctx, name, arguments...)
	return err
}

func (runner ExecRunner) Output(ctx context.Context, name string, arguments ...string) (string, error) {
	output := &boundedCommandOutput{limit: 8 << 10}
	command := exec.CommandContext(ctx, processlaunch.SystemTool(name), arguments...)
	command.Env = runner.Environment
	if command.Env == nil {
		command.Env = withoutServiceManagerProtocol(os.Environ())
	}
	processlaunch.ConfigureBackground(command)
	command.Stdout, command.Stderr = output, output
	if err := command.Run(); err != nil {
		return output.String(), &CommandError{Tool: name, Output: output.String(), Cause: err}
	}
	return output.String(), nil
}

// withoutServiceManagerProtocol drops the variables a service manager sets for the service's own main
// process. A child that inherits them (systemctl, for one) sends notifications that the manager
// rejects as coming from a process other than the main one, logging it every time.
func withoutServiceManagerProtocol(environment []string) []string {
	kept := make([]string, 0, len(environment))
	for _, entry := range environment {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "NOTIFY_SOCKET", "WATCHDOG_PID", "WATCHDOG_USEC", "LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES":
			continue
		}
		kept = append(kept, entry)
	}
	return kept
}

type CommandError struct {
	Tool   string
	Output string
	Cause  error
}

func (e *CommandError) Error() string {
	excerpt := e.Excerpt()
	if excerpt == "" {
		return fmt.Sprintf("%s: %v", e.Tool, e.Cause)
	}
	return fmt.Sprintf("%s: %v: %s", e.Tool, e.Cause, excerpt)
}

// ExitCode is the tool's exit status, or -1 when it did not exit (not started, killed, cancelled).
func (e *CommandError) ExitCode() int {
	var exit *exec.ExitError
	if errors.As(e.Cause, &exit) {
		return exit.ExitCode()
	}
	return -1
}

// Excerpt is the end of the tool's output (where systemctl, launchctl and sc.exe put the reason), at most
// commandExcerptBytes, on one line without control characters, with every NAME=value shown as NAME=… so no
// environment or property value is carried.
func (e *CommandError) Excerpt() string { return commandOutputExcerpt(e.Output) }

// FailureDetail names the tool, its exit code and the reason it printed, for the uninstall failure that a user and
// a support event read (hostinstall.FailureDetail).
func (e *CommandError) FailureDetail() string {
	detail := fmt.Sprintf("%s exit %d", e.Tool, e.ExitCode())
	if excerpt := e.Excerpt(); excerpt != "" {
		detail += ": " + excerpt
	}
	return detail
}

const commandExcerptBytes = 512

var (
	commandAssignment = lazyre.New(`([A-Za-z0-9_.-]+)=\S*`)
	terminalEscape    = lazyre.New(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)?|.)`)
)

func commandOutputExcerpt(output string) string {
	output = strings.ToValidUTF8(output, "")
	if len(output) > 4*commandExcerptBytes {
		output = output[len(output)-4*commandExcerptBytes:]
	}
	output = terminalEscape.ReplaceAllString(output, "")
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 || r == utf8.RuneError {
			return ' '
		}
		return r
	}, output)
	cleaned = commandAssignment.ReplaceAllString(strings.Join(strings.Fields(cleaned), " "), "$1=…")
	if len(cleaned) > commandExcerptBytes {
		cleaned = strings.ToValidUTF8(cleaned[len(cleaned)-commandExcerptBytes:], "")
		cleaned = "…" + strings.TrimLeft(cleaned, " ")
	}
	return cleaned
}
func (e *CommandError) Unwrap() error { return e.Cause }

type boundedCommandOutput struct {
	bytes []byte
	limit int
}

func (w *boundedCommandOutput) Write(data []byte) (int, error) {
	consumed := len(data)
	remaining := w.limit - len(w.bytes)
	if remaining > 0 {
		if len(data) > remaining {
			data = data[:remaining]
		}
		w.bytes = append(w.bytes, data...)
	}
	return consumed, nil
}
func (w *boundedCommandOutput) String() string { return string(w.bytes) }

type SystemdController struct {
	Runner Runner
	Unit   string
	// KeepDisabled: replacing a unit the owner disabled restarts it on the new declaration without enabling it.
	KeepDisabled bool
}

func (c SystemdController) disabled(ctx context.Context) bool {
	runner, ok := c.Runner.(OutputRunner)
	if !ok {
		return false
	}
	state, err := runner.Output(ctx, "systemctl", "show", c.unit(), "--property=UnitFileState", "--value")
	return err == nil && strings.TrimSpace(state) == "disabled"
}

func (c SystemdController) unit() string {
	if c.Unit != "" {
		return c.Unit
	}
	return "paperboat-runtime-host.service"
}

func (c SystemdController) Apply(ctx context.Context, _ string, upgrading bool) error {
	if c.Runner == nil {
		return ErrInvalidDefinition
	}
	if err := c.Runner.Run(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	keepDisabled := upgrading && c.KeepDisabled && c.disabled(ctx)
	if !keepDisabled {
		if err := c.Runner.Run(ctx, "systemctl", "enable", "--now", c.unit()); err != nil {
			return err
		}
	}
	if upgrading {
		if err := c.Runner.Run(ctx, "systemctl", "restart", c.unit()); err != nil {
			return err
		}
	}
	return c.Runner.Run(ctx, "systemctl", "is-active", "--quiet", c.unit())
}

func (c SystemdController) Remove(ctx context.Context, definitionPath string) error {
	if c.Runner == nil {
		return ErrInvalidDefinition
	}
	// Removal is idempotent (uninstall's sessions stage failed on a normal install): a unit that is absent, already
	// stopped or still deactivating counts as removed once systemd shows it is not running; a failure is retried once.
	if err := c.Runner.Run(ctx, "systemctl", "disable", "--now", c.unit()); err != nil && !c.absent(err) {
		// Only systemctl's own refusal is retried; anything else (a cancelled context, a process that ended while
		// removing its own service) is returned as it is.
		var refused *CommandError
		if !errors.As(err, &refused) {
			return err
		}
		if retryErr := c.retryRemoval(ctx, []string{"disable", "--now", c.unit()}); retryErr != nil {
			return retryErr
		}
	}
	if err := os.Remove(definitionPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := c.Runner.Run(ctx, "systemctl", "daemon-reload"); err != nil && !c.absent(err) {
		return err
	}
	if err := c.Runner.Run(ctx, "systemctl", "reset-failed", c.unit()); err != nil && !c.absent(err) && !c.stopped(ctx) {
		return err
	}
	return nil
}

// systemdRemovalRetryDelay spaces the one retry of a refused stop (a unit still deactivating settles in it).
var systemdRemovalRetryDelay = 500 * time.Millisecond

func (c SystemdController) absent(err error) bool {
	return systemdUnitAbsent(err) || systemdNotRunning(err)
}

// systemdNotRunning recognises a machine systemd does not run (a container): systemctl is not installed, or it
// reports that the system was not booted with systemd. No unit can exist or run there, so removing one is done.
func systemdNotRunning(err error) bool {
	var commandErr *CommandError
	if !errors.As(err, &commandErr) {
		return false
	}
	if errors.Is(commandErr.Cause, exec.ErrNotFound) || errors.Is(commandErr.Cause, os.ErrNotExist) {
		return true
	}
	return strings.Contains(strings.ToLower(commandErr.Output), "not been booted with systemd")
}

// retryRemoval repeats a refused `disable --now` once; a unit that systemd then shows is not running is removed
// whatever the retry said.
func (c SystemdController) retryRemoval(ctx context.Context, arguments []string) error {
	timer := time.NewTimer(systemdRemovalRetryDelay)
	select {
	case <-ctx.Done():
		timer.Stop()
		return ctx.Err()
	case <-timer.C:
	}
	err := c.Runner.Run(ctx, "systemctl", arguments...)
	if err == nil || c.absent(err) || c.stopped(ctx) {
		return nil
	}
	return err
}

func systemdUnitAbsent(err error) bool {
	var commandErr *CommandError
	if !errors.As(err, &commandErr) {
		return false
	}
	output := strings.ToLower(commandErr.Output)
	return strings.Contains(output, "unit") && (strings.Contains(output, "not loaded") || strings.Contains(output, "not found") || strings.Contains(output, "does not exist"))
}

type LaunchdController struct {
	Runner Runner
	UID    int
	Label  string
}

func launchdServiceAbsent(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	var commandErr *CommandError
	if errors.As(err, &commandErr) {
		message += " " + strings.ToLower(commandErr.Output) // the whole output: Error shows only its end
	}
	return strings.Contains(message, "no such process") ||
		strings.Contains(message, "could not find service") ||
		strings.Contains(message, "service not found") ||
		strings.Contains(message, "domain does not support specified action") ||
		strings.Contains(message, "does not exist")
}

func launchdStartRetryable(err error) bool {
	if launchdServiceAbsent(err) {
		return true
	}
	var commandErr *CommandError
	if !errors.As(err, &commandErr) {
		return false
	}
	var exitError interface{ ExitCode() int }
	return errors.As(commandErr.Cause, &exitError) && exitError.ExitCode() == 37
}

func (c LaunchdController) label() string {
	if c.Label != "" {
		return c.Label
	}
	return DaemonLabel
}

func (c LaunchdController) domain() string { return "system" }

func (c LaunchdController) service() string { return c.domain() + "/" + c.label() }

func (c LaunchdController) Apply(ctx context.Context, path string, upgrading bool) error {
	if c.Runner == nil || c.UID < 0 {
		return ErrInvalidDefinition
	}
	operationCtx, cancel, err := nativeServiceContext(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	// The old job must be gone before bootstrap: while it is still exiting, bootstrap fails, print
	// and a plain kickstart succeed on the dying job, and the new declaration is never loaded.
	if upgrading {
		if err := c.bootoutAndWait(operationCtx); err != nil {
			return err
		}
	}
	// A disabled job never starts (bootstrap refuses, kickstart never runs it): keep the owner's choice, the
	// written declaration runs once they enable it (systemd: a disabled unit is not started either).
	if c.disabled(operationCtx) {
		return ErrServiceDisabled
	}
	return c.startJob(operationCtx, path, true, true)
}

// Disabled reports the owner's `launchctl disable` override (see disabled) to callers outside this package: the
// automatic updater's daemon probe counts such a job, even one still loaded, as not enabled.
func (c LaunchdController) Disabled(ctx context.Context) bool { return c.disabled(ctx) }

// disabled reads launchd's per-domain override that `launchctl disable` sets ("label" => disabled, or
// => true before macOS 13).
// An unreadable list counts as enabled: the start then reports its own failure.
func (c LaunchdController) disabled(ctx context.Context) bool {
	runner, ok := c.Runner.(OutputRunner)
	if !ok {
		return false
	}
	output, err := runner.Output(ctx, "launchctl", "print-disabled", c.domain())
	if err != nil {
		return false
	}
	quoted := strconv.Quote(c.label())
	for _, line := range strings.Split(output, "\n") {
		name, value, found := strings.Cut(strings.TrimSpace(line), "=>")
		value = strings.TrimSpace(value)
		if found && strings.TrimSpace(name) == quoted && (value == "disabled" || value == "true") {
			return true
		}
	}
	return false
}

// startJob owns launchd's bootout/bootstrap reservation race for both install
// and transactional restart paths. A successful stale print is not sufficient:
// the label must still accept kickstart before the job is considered started.
// Callers that need a new process stop the job first (bootout).
func (c LaunchdController) startJob(ctx context.Context, path string, bootstrap, verify bool) error {
	service := c.service()
	var refusedSince time.Time
	for {
		if bootstrap {
			if err := c.Runner.Run(ctx, "launchctl", "bootstrap", c.domain(), path); err != nil {
				if c.Runner.Run(ctx, "launchctl", "print", service) != nil {
					// The bootout race settles while the old job exits; a refusal that outlasts that is launchd's
					// answer, returned with its output instead of aging into the 90 s operation deadline (GO-4Q).
					if refusedSince.IsZero() {
						refusedSince = launchdNow()
					} else if launchdNow().Sub(refusedSince) >= launchdBootstrapRefusalBound {
						return err
					}
					if waitErr := waitLaunchdRetry(ctx, err); waitErr != nil {
						return waitErr
					}
					continue
				}
			}
			refusedSince = time.Time{} // accepted (or already loaded): a later refusal gets its own bound
		}
		// Plain kickstart starts a stopped job and leaves a running one alone, like systemctl start.
		// A RunAtLoad job is already starting after bootstrap; -k killed it and paid a second
		// startup on every macOS install, setup and restart (tailscale: load, then start).
		err := c.Runner.Run(ctx, "launchctl", "kickstart", service)
		if err == nil {
			if verify {
				return c.Runner.Run(ctx, "launchctl", "print", service)
			}
			return nil
		}
		if !launchdStartRetryable(err) || path == "" {
			return err
		}
		bootstrap = true
		if waitErr := waitLaunchdRetry(ctx, ErrLifecycleNotReady); waitErr != nil {
			return waitErr
		}
	}
}

// launchdBootstrapRefusalBound is how long a refused bootstrap is retried; an old job's exit fits well inside it.
var launchdBootstrapRefusalBound = 30 * time.Second

var launchdNow = time.Now

func waitLaunchdRetry(ctx context.Context, cause error) error {
	timer := time.NewTimer(500 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return errors.Join(cause, ctx.Err())
	case <-timer.C:
		return nil
	}
}

func (c LaunchdController) Remove(ctx context.Context, _ string) error {
	return c.bootoutAndWait(ctx)
}

// bootout returns before launchd has necessarily reaped the process. Keep the
// declaration until the exact job is absent; SIGTERMed is still registered.
func (c LaunchdController) bootoutAndWait(ctx context.Context) error {
	if c.Runner == nil || c.UID < 0 {
		return ErrInvalidDefinition
	}
	operationCtx, cancel, err := nativeServiceContext(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	return c.bootoutService(operationCtx, c.service())
}

func (c LaunchdController) bootoutService(operationCtx context.Context, service string) error {
	if err := c.Runner.Run(operationCtx, "launchctl", "bootout", service); err != nil {
		if launchdServiceAbsent(err) {
			return nil
		}
		return err
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		err := c.Runner.Run(operationCtx, "launchctl", "print", service)
		if launchdServiceAbsent(err) {
			return nil
		}
		if err != nil {
			return err
		}
		select {
		case <-operationCtx.Done():
			return operationCtx.Err()
		case <-ticker.C:
		}
	}
}
