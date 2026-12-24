package hostruntimecmd

import (
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsbuild"
	"io"
	"os"
	"reflect"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/causetext"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/ownerpath"
)

// CommandFailure carries only package-authored public prose; diagnostic causes remain inspectable.
// Its fields stay private so callers cannot promote arbitrary process output to a public message.
type CommandFailure struct {
	message string
	causes  []error
	// step is the failed step a privileged child reported on its stderr, for callers that do not show that stderr (--json).
	step string
	// background: the work has not failed, it is still finishing after pb stopped waiting for it.
	background bool
}

// StillFinishingFailure ends a command that stopped waiting for work still running in the background: not a
// failure, so it is shown as written, without "could not finish" (the command still exits non-zero).
func StillFinishingFailure(message string, causes ...error) error {
	failure := runtimeFailure(message, causes...).(*CommandFailure)
	failure.background = true
	return failure
}

// StillFinishing reports whether the work is still finishing in the background.
func (e *CommandFailure) StillFinishing() bool { return e.background }

// FailedStep is the step that failed, when a privileged child named it.
func (e *CommandFailure) FailedStep() string {
	if e == nil {
		return ""
	}
	return e.step
}

func (e *CommandFailure) Error() string {
	if e == nil {
		return "host runtime command failed"
	}
	return e.message
}
func (e *CommandFailure) Unwrap() []error {
	if e == nil {
		return nil
	}
	return e.causes
}

// Messages are fixed prose authored by this package. Causes stay private and
// inspectable by the final invocation owner.
func runtimeFailure(message string, causes ...error) error {
	retained := make([]error, 0, len(causes))
	for _, cause := range causes {
		if cause != nil {
			retained = append(retained, cause)
		}
	}
	return &CommandFailure{message: message, causes: retained}
}

// installFailure is a failed install step's error. Another install holding the lock, and an unfinished restore, say
// so and what to do, instead of the step's message (which would send the user to approve administrator access).
func installFailure(message string, causes ...error) error {
	switch joined := errors.Join(causes...); {
	case errors.Is(joined, installlock.ErrBusy):
		message = installlock.ErrBusy.Error()
	case errors.Is(joined, service.ErrLifecycleRollbackIncomplete):
		message = rollbackIncompleteMessage
	}
	return runtimeFailure(message, causes...)
}

func runtimeContextFailure(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	if cause := context.Cause(ctx); cause != nil && cause != ctx.Err() {
		return errors.Join(ctx.Err(), cause)
	}
	return ctx.Err()
}

// errHostdStoppedServing ends a hostd that a signal stopped while it was the serving generation. The exit is not
// clean on purpose: launchd (KeepAlive SuccessfulExit false) and systemd (Restart=on-failure) keep a generation that
// exits 0 down, which is right only for one that handed over; a plain `kill` left the machine offline for good.
var errHostdStoppedServing = errors.New("hostd stopped by a signal")

// errAlreadyEnrolled refuses a fresh pairing over this OS user's existing enrollment.
var errAlreadyEnrolled = runtimeFailure("this OS user already has a Paperboat machine enrollment; if it was removed from the account, run `pb login` to add it again; to complete or repair it, sign in to the same account and run `pb setup --name <machine-alias>`; run `pb uninstall` only before enrolling another account")

// expectedRuntimeFailure reports a terminal failure that is not a fault in pb, so it is observed and not sent as an
// exception: a signal stopping hostd (GO-3A), pairing an enrolled account again (GO-39), sudo refusing or missing
// (GO-4T), or a state directory another account can change (the machine's doing). A failure joined beside any of them is still sent.
func expectedRuntimeFailure(err error) bool {
	var unsupported *windowsbuild.UnsupportedWindowsError
	return runtimeCausesOnly(err, errHostdStoppedServing, errAlreadyEnrolled, ownerpath.ErrChangeableByOthers) || SudoRefused(err) ||
		errors.As(err, &unsupported)
}

// SudoRefused follows single wrappers to the authored failure that carries sudo's refusal. That failure also keeps
// sudo's exit status and the install inventory's copy of the refusal among its causes.
func SudoRefused(err error) bool {
	for count := 0; err != nil && count < 8; count++ {
		if failure, ok := err.(*CommandFailure); ok && failure != nil {
			for _, cause := range failure.causes {
				if _, refused := cause.(*AdministratorRequiredError); refused {
					return true
				}
			}
		}
		switch wrapped := err.(type) {
		case interface{ Unwrap() []error }:
			children := wrapped.Unwrap()
			if len(children) != 1 {
				return false
			}
			err = children[0]
		case interface{ Unwrap() error }:
			err = wrapped.Unwrap()
		default:
			return false
		}
	}
	return false
}

// Complete, bounded proof is required before absence, cancellation, or a
// domain outcome may authorize recovery or suppress a terminal fault.
func runtimeCausesOnly(err error, allowed ...error) bool {
	if err == nil {
		return false
	}
	pending := []error{err}
	seen := map[error]bool{}
	for visited := 0; len(pending) > 0; visited++ {
		if visited >= 32 {
			return false
		}
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if current == nil {
			return false
		}
		value := reflect.ValueOf(current)
		switch value.Kind() {
		case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Interface, reflect.Chan:
			if value.IsNil() {
				return false
			}
		}
		if value.Comparable() {
			if seen[current] {
				return false
			}
			seen[current] = true
		}

		// Exact package-owned sentinel identity is authoritative, including
		// static sentinels which wrap another domain sentinel. Sibling causes
		// are still checked independently; arbitrary Is hooks are never used.
		sentinel := false
		if value.Comparable() {
			for _, candidate := range allowed {
				if current == candidate {
					sentinel = true
					break
				}
			}
		}
		if sentinel {
			continue
		}
		if joined, ok := current.(interface{ Unwrap() []error }); ok {
			children := joined.Unwrap()
			if len(children) == 0 {
				return false
			}
			pending = append(pending, children...)
			continue
		}
		if wrapped, ok := current.(interface{ Unwrap() error }); ok {
			if child := wrapped.Unwrap(); child != nil {
				pending = append(pending, child)
				continue
			}
		}
		matched := false
		for _, candidate := range allowed {
			if value.Comparable() && current == candidate {
				matched = true
				break
			}
			if native, ok := current.(syscall.Errno); ok {
				switch candidate {
				case os.ErrNotExist, os.ErrPermission, os.ErrExist:
					if native.Is(candidate) {
						matched = true
					}
				}
				if matched {
					break
				}
			}

		}
		if !matched {
			return false
		}
	}
	return true
}

func observeRuntimeFailure(ctx context.Context, operation string, err error) {
	if err != nil {
		errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", operation, "command", "command_failed", err)
	}
}

func runtimeFailureIfAny(message string, causes ...error) error {
	for _, cause := range causes {
		if cause != nil {
			return runtimeFailure(message, causes...)
		}
	}
	return nil
}

type runtimeHTTPFailure struct{ status int }

func (runtimeHTTPFailure) Error() string           { return "host runtime HTTP request failed" }
func (e runtimeHTTPFailure) DiagnosticStatus() int { return e.status }

// Already reported component failures are pruned only at their authoritative
// producer boundary. Independent cleanup remains owned by the command fence.
func unreportedRuntimeFailure(err error) error {
	seen := map[error]bool{}
	remaining := 32
	ownedCount := 0
	var visit func(error) (error, bool)
	visit = func(current error) (error, bool) {
		remaining--
		if remaining < 0 || current == nil {
			return nil, false
		}
		value := reflect.ValueOf(current)
		switch value.Kind() {
		case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Interface, reflect.Chan:
			if value.IsNil() {
				return nil, false
			}
		}
		if value.Comparable() {
			if seen[current] {
				return nil, false
			}
			seen[current] = true
		}
		if owned, ok := current.(interface{ RuntimeLifecycleFailureOwned() bool }); ok && owned.RuntimeLifecycleFailureOwned() {
			ownedCount++
			return nil, true
		}
		if joined, ok := current.(interface{ Unwrap() []error }); ok {
			children := joined.Unwrap()
			if len(children) == 0 {
				return current, true
			}
			before := ownedCount
			pending := make([]error, 0, len(children))
			for _, child := range children {
				unowned, valid := visit(child)
				if !valid {
					return nil, false
				}
				if unowned != nil {
					pending = append(pending, unowned)
				}
			}
			if before == ownedCount {
				return current, true
			}
			if failure, ok := current.(*CommandFailure); ok && len(pending) > 0 {
				rebuilt := runtimeFailure(failure.message, pending...).(*CommandFailure)
				rebuilt.step, rebuilt.background = failure.step, failure.background
				return rebuilt, true
			}
			return errors.Join(pending...), true
		}
		if wrapped, ok := current.(interface{ Unwrap() error }); ok {
			if child := wrapped.Unwrap(); child != nil {
				before := ownedCount
				unowned, valid := visit(child)
				if valid && before == ownedCount {
					return current, true
				}
				return unowned, valid
			}
		}
		return current, true
	}
	unowned, valid := visit(err)
	if !valid {
		return err
	}
	return unowned
}

func readRuntimeToken(file *os.File) (token []byte, resultErr error) {
	defer func() {
		if err := file.Close(); err != nil {
			resultErr = withCleanup("closing the runtime token file failed", resultErr, err)
			token = nil
		}
	}()
	token, err := io.ReadAll(io.LimitReader(file, 33))
	if err != nil {
		return nil, runtimeFailure("reading the runtime token file failed", err)
	}
	if len(token) != 32 {
		return nil, runtimeFailure("runtime token file has an invalid size")
	}
	return token, nil
}

func runtimeShutdownCause(ctx context.Context) error {
	cause := runtimeContextFailure(ctx)
	if runtimeCausesOnly(cause, context.Canceled) {
		return nil
	}
	return cause
}

// FailureMessage returns the innermost authored runtime or installation
// failure message. These messages are fixed prose without paths, process
// output or identities, so the final command owner may present them.
func FailureMessage(err error) (string, bool) {
	if message, ok := hostinstall.FailureMessage(err); ok {
		return message, true
	}
	var failure *CommandFailure
	if !errors.As(err, &failure) || failure == nil || failure.message == "" {
		return "", false
	}
	for len(failure.causes) > 0 {
		var inner *CommandFailure
		if !errors.As(failure.causes[0], &inner) || inner == nil || inner.message == "" {
			break
		}
		failure = inner
	}
	return failure.message, true
}

// withCleanup attaches cleanup failures to a primary result without
// relabeling it. A successful cleanup returns the primary error unchanged;
// when both fail, the primary stays first so its message is presented.
func withCleanup(message string, primary error, cleanups ...error) error {
	cleanup := runtimeFailureIfAny(message, cleanups...)
	if cleanup == nil {
		return primary
	}
	if primary == nil {
		return cleanup
	}
	return errors.Join(primary, cleanup)
}

// errAdministratorApproval marks the refusal of the sudo approval pairing needs, for example
// when there is no terminal to ask for a password.
var errAdministratorApproval = errors.New("administrator approval was not granted")

// errRecipeNeedsRoot marks a recipe install (PB_RECIPE) without root or passwordless sudo: it never
// asks for a password, so it names both ways out (PLAN F26).
var errRecipeNeedsRoot = errors.New("a recipe install needs root or passwordless sudo")

const recipeNeedsRootMessage = "Installing needs root or passwordless sudo, and this shell has neither. Run the installer as root (in Docker the default user is root), or allow passwordless sudo for this user. Recipe installs never ask for a password, so they never hang a CI job."

// privilegedStepError is a privileged service step (sudo ... __runtime-service) that exited non-zero. Output is what
// it printed last: its own cause line, for example why the daemon it started exited.
type privilegedStepError struct {
	Err    error
	Output string
}

func (e *privilegedStepError) Error() string {
	text := "administrator approval or service installation failed"
	if reason := privilegedReason(e); reason != "" {
		text += ": " + reason // the reason reaches the failure record and the error report, not only the terminal
	}
	return text + ": " + e.Err.Error()
}
func (e *privilegedStepError) Unwrap() error { return e.Err }

// privilegedReason is the last line the privileged step printed (its "pb: cause:" line when it ended in failure),
// bounded; "" when there is none.
func privilegedReason(err error) string {
	var step *privilegedStepError
	if !errors.As(err, &step) {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(step.Output), "\n")
	reason := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[len(lines)-1]), "pb:")), "cause:"))
	if len(reason) > 400 {
		reason = reason[:400] + "..."
	}
	return reason
}

// FailureCause is why a host runtime command failed, for its caller to print and put in --json beside the authored
// message: the privileged step's own reason (shown: it already printed it), else the failure's cause text. "" when err
// carries no cause.
func FailureCause(err error) (cause string, shown bool) {
	if reason := privilegedReason(err); reason != "" {
		return reason, true
	}
	var failure *CommandFailure
	if !errors.As(err, &failure) || failure == nil || len(failure.causes) == 0 {
		return "", false
	}
	return causetext.Text(errors.Join(failure.causes...)), false
}

type installationStageError struct {
	Stage string
	Cause error
	// TokenSpent: the failure was reported and the setup rolled back, so the enrollment token cannot be reused.
	TokenSpent bool
}

func (e *installationStageError) Error() string {
	message := e.message()
	if e != nil && e.TokenSpent {
		message = strings.Replace(message, "retry pairing with the same enrollment token file", "create a new enrollment with Add machine and pair again", 1)
	}
	return message
}

const teamSSOMessage = "This computer belongs to a team that requires single sign-on. Sign in to the console through your company's identity provider, then run this command again."

// otherAccountMessage: the machine key kept after a failed pair (or a working enrollment) belongs to another
// account; only an uninstall drops it. commandhint rewrites `pb` to a working, quoted path when pb is not on PATH.
const otherAccountMessage = "This computer is still enrolled in another Paperboat account. Run `pb uninstall` first, then pair again."

func (e *installationStageError) message() string {
	if e != nil && errors.Is(e.Cause, errRecipeNeedsRoot) {
		return recipeNeedsRootMessage
	}
	if e != nil && e.Stage == "service_install" && errors.Is(e.Cause, errAdministratorApproval) {
		return "Machine pairing needs administrator approval (sudo) to install its system service, and sudo could not get it. Run pair from a terminal where sudo can ask for your password, or allow passwordless sudo for this account, then retry pairing with the same enrollment token file."
	}
	step := "an internal installation step"
	if e != nil {
		switch e.Stage {
		case "artifact_verification":
			step = "verifying the runtime artifact"
		case "service_install":
			if reason := privilegedReason(e.Cause); reason != "" {
				return "Machine pairing failed while installing system services: " + reason + ". Run pb doctor, then retry pairing with the same enrollment token file."
			}
			step = "installing system services"
		case "service_readiness":
			if reason := privilegedReason(e.Cause); reason != "" {
				return "Machine pairing failed while confirming system service readiness: " + reason + ". Run pb doctor, then retry pairing with the same enrollment token file."
			}
			step = "confirming system service readiness"
			var probe *readinessProbeError
			if errors.As(e.Cause, &probe) && probe.Probe != "" {
				return "Machine pairing failed while confirming system service readiness: " + probe.Probe + " was not ready within 90 seconds. Run pb doctor, then retry pairing with the same enrollment token file."
			}
		case "daemon_readiness":
			cause := ""
			if e.Cause != nil {
				cause = ": " + e.Cause.Error()
			}
			return "Machine pairing failed while binding the local daemon" + cause + ". The committed runtime was retained; rerun the same pair command to finish it (its token file is not needed again)."
		case "environment_readiness":
			return "Machine pairing failed while preparing managed environment variables. The committed runtime was retained; unlock your ENV vault to deliver them."
		}
	}
	return "Machine pairing failed while " + step + ". Run pb doctor, then retry pairing with the same enrollment token file."
}
func (e *installationStageError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// Readiness probes a pairing waits on, in order; the name of the one still pending is shown on timeout.
const (
	probeHelperHealth       = "the Paperboat host process"
	probeWorkerGeneration   = "the runtime worker generation"
	probeServerHeartbeat    = "the runtime's server heartbeat"
	probeSystemServiceScope = "the system service registration (launchd/systemd)"
	probeUpdaterSocket      = "the managed updater service"
)

// readinessProbeError names the readiness probe that was still pending when the readiness wait timed out.
type readinessProbeError struct {
	Probe string
	Err   error
}

func (e *readinessProbeError) Error() string {
	if e.Err == nil {
		return "readiness probe not satisfied: " + e.Probe
	}
	return "readiness probe not satisfied: " + e.Probe + ": " + e.Err.Error()
}
func (e *readinessProbeError) Unwrap() error { return e.Err }

// DiagnosticReadinessProbe is the probe's fixed key for the GlitchTip readiness_probe tag.
func (e *readinessProbeError) DiagnosticReadinessProbe() string {
	switch e.Probe {
	case probeHelperHealth:
		return "helper_health"
	case probeWorkerGeneration:
		return "worker_generation"
	case probeServerHeartbeat:
		return "server_heartbeat"
	case probeSystemServiceScope:
		return "system_service_scope"
	case probeUpdaterSocket:
		return "updater_socket"
	}
	return ""
}

// readinessFailures names what a timed-out readiness poll saw first and last: the last failure alone hides a different
// cause that the later retries buried. One failed probe is reported once.
func readinessFailures(first, last error, failedProbes int) error {
	if failedProbes < 2 || first == nil {
		return last
	}
	return errors.Join(runtimeFailure("first readiness failure", first), runtimeFailure("last readiness failure", last))
}
