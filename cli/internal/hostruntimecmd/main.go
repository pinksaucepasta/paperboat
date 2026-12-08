package hostruntimecmd

import (
	"context"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/causetext"
	"github.com/pinksaucepasta/paperboat/cli/internal/commandhint"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// MaintenanceBusyExitCode preserves a pre-stop refusal across Unix elevation.
const MaintenanceBusyExitCode = 75
const UpdateVerificationExitCode = 76
const LegacyCarrierRunningExitCode = 77

// InsufficientSpaceExitCode preserves a staging refusal for lack of disk space across Unix elevation.
const InsufficientSpaceExitCode = 78

// UpdateNotReadyExitCode preserves "the new version did not start, the previous one was restored"
// across Unix elevation.
const UpdateNotReadyExitCode = 79

// NoPendingInstallationExitCode preserves "rollback found no journal: the install already committed"
// across Unix elevation.
const NoPendingInstallationExitCode = 80

// RollbackIncompleteExitCode preserves "the command failed and restoring the previous state did not finish".
const RollbackIncompleteExitCode = 81

// TrustPendingExitCode preserves "the certificate was not approved; browser HTTPS stays pending" across elevation.
const TrustPendingExitCode = 82

const rollbackIncompleteMessage = "The command failed, and restoring the previous state did not finish, so parts of Paperboat may run different versions. Run pb doctor to see why, then run the same command again: it finishes the restore first."

// ServiceUsageExitCode (sysexits EX_USAGE) is a privileged service asked for an operation it does not
// have: a newer pb driving an older build. The caller maps it to a typed error; it never parses output.
const ServiceUsageExitCode = 64

// serviceUsageError is an unknown privileged service operation or argument.
type serviceUsageError struct{ message string }

func (e serviceUsageError) Error() string { return e.message }

const usage = `pb daemon internal host runtime.

Usage:
  pb daemon __runtime-hostd
  pb daemon __runtime-worker
  pb daemon __runtime-session-owner
  pb daemon __runtime-updated
  pb daemon __runtime-activate
  pb daemon __runtime-local-daemon

This entry point is managed by Paperboat services and is not a user command.`

func run(args []string, stdout, stderr io.Writer) int {
	return execute(context.Background(), args, os.Stdin, stdout, stderr)
}

// Execute runs a validated host-runtime mode from the endpoint daemon or short-lived service management command.
func Execute(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if ctx == nil || stdin == nil || stdout == nil || stderr == nil {
		return 2
	}
	return execute(ctx, args, stdin, stdout, stderr)
}

func execute(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if supportref.FromContext(ctx) == "" {
		ctx = supportref.WithContext(ctx, supportref.New())
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		if _, err := fmt.Fprintln(stdout, usage); err != nil {
			return finishRuntimeCommand(ctx, "help", stderr, runtimeFailure("host runtime help could not be written", err), 1)
		}
		return 0
	}

	if args[0] == "version" || args[0] == "--version" || args[0] == "-v" {
		if _, err := fmt.Fprintf(stdout, "pb %s (%s)\n", buildinfo.Version, buildinfo.Commit); err != nil {
			return finishRuntimeCommand(ctx, "version", stderr, runtimeFailure("host runtime version could not be written", err), 1)
		}
		return 0
	}
	if args[0] == "bootstrap" {
		if err := runBootstrap(ctx, args[1:], stdin, stdout, stderr); err != nil {
			return finishRuntimeCommand(ctx, args[0], stderr, err, 1)
		}
		return 0
	}
	if args[0] == "service" {
		if err := runServiceCommand(ctx, args[1:], stdin, stdout, stderr); err != nil {
			return finishRuntimeCommand(ctx, args[0], stderr, err, serviceFailureExitCode(err))
		}
		return 0
	}
	if args[0] == "purge" {
		if err := runPurgeCommand(ctx, args[1:], stdin, stdout, stderr); err != nil {
			return finishRuntimeCommand(ctx, args[0], stderr, err, 1)
		}
		return 0
	}
	if args[0] == "doctor" {
		if err := runDoctor(ctx, args[1:], stdout, stderr); err != nil {
			return finishRuntimeCommand(ctx, args[0], stderr, err, 1)
		}
		return 0
	}
	if args[0] == "run" {
		if len(args) != 1 {
			return finishRuntimeCommand(ctx, "daemon", stderr, runtimeFailure("run does not accept arguments"), 2)
		}
		if err := runProduction(ctx, stdout); err != nil {
			return finishRuntimeCommand(ctx, args[0], stderr, err, 1)
		}
		return 0
	}
	if args[0] == "hostd" {
		if err := runHostd(ctx, args[1:], stdout); err != nil {
			if isHostdOwnerSwitch(err) {
				// The owner asked for the other mode: a restart, not a failure to report.
				_, _ = fmt.Fprintf(stderr, "pb: %v\n", err)
				return service.WorkloadRestartExitCode
			}
			return finishRuntimeCommand(ctx, args[0], stderr, err, 1)
		}
		return 0
	}
	if args[0] == "session-owner" {
		if err := runSessionOwner(ctx, args[1:], stdout, stderr); err != nil {
			return finishRuntimeCommand(ctx, args[0], stderr, err, 1)
		}
		return 0
	}
	if args[0] == "carrier" {
		if err := runCarrier(ctx, args[1:], stdout, stderr); err != nil {
			return finishRuntimeCommand(ctx, args[0], stderr, err, 1)
		}
		return 0
	}
	if args[0] == "worker" {
		if err := runWorker(ctx, args[1:], stdin, stdout, stderr); err != nil {
			return finishRuntimeCommand(ctx, args[0], stderr, err, 1)
		}
		return 0
	}
	if args[0] == "updated" {
		if err := runUpdated(ctx, args[1:], stdout, stderr); err != nil {
			return finishRuntimeCommand(ctx, args[0], stderr, err, 1)
		}
		return 0
	}
	if args[0] == "activate" {
		if err := runActivator(ctx, args[1:], stdout, stderr); err != nil {
			return finishRuntimeCommand(ctx, args[0], stderr, err, 1)
		}
		return 0
	}
	if args[0] == "local-daemon-service" {
		return executeLocalDaemonService(ctx, args[1:], stdout, stderr)
	}

	return finishRuntimeCommand(ctx, "command", stderr, runtimeFailure("unknown command"), 2)
}

func writeError(w io.Writer, err error) {
	if err == nil {
		return
	}
	_, _ = fmt.Fprintln(w, "pb: "+commandhint.Rewrite(runtimeFailureMessage(err)))
}

func runtimeFailureMessage(err error) string {
	if runtimeCausesOnly(err, hostinstall.ErrLegacyCarrierRunning) {
		return hostinstall.ErrLegacyCarrierRunning.Error()
	}
	if failure, ok := err.(*CommandFailure); ok && failure != nil {
		return failure.message
	}
	var remote *elevation.RemoteError
	if errors.As(err, &remote) && remote != nil {
		if message := elevation.RuntimeInstallFailureMessage(remote.Code); message != "" {
			// The helper's message is the step plus its cause (RuntimeStepFailureMessage).
			if strings.HasPrefix(remote.Message, message) {
				message = strings.TrimSpace(remote.Message)
			}
			return message + " Run pb doctor, then retry."
		}
	}
	// A step that failed in this (unelevated) process, such as the readiness wait of a first pair, names itself too:
	// without this the user saw only the generic string below (a Windows test VM, Windows test machine: first pair after ~100 s).
	var named interface{ ElevationFailureCode() string }
	if errors.As(err, &named) {
		if message := elevation.RuntimeStepFailureMessage(err); message != "" {
			return message + " Run pb doctor, then run the same command again."
		}
	}
	switch {
	case errors.Is(err, service.ErrLifecycleRollbackIncomplete):
		return rollbackIncompleteMessage
	case errors.Is(err, elevation.ErrElevationRestrictedJob):
		return elevation.ErrElevationRestrictedJob.Error()
	case errors.Is(err, bootstrap.ErrEnrollmentTokenExpired):
		return "The enrollment token expired. Create a new enrollment with Add machine and retry."
	case errors.Is(err, bootstrap.ErrEnrollmentTokenUsed):
		return "The enrollment token was already used. Rerun the original pairing command on its machine to resume it, or create a new enrollment with Add machine."
	case errors.Is(err, bootstrap.ErrEnrollmentTokenInvalid):
		return "The enrollment token was revoked or invalid. Create a new enrollment with Add machine and retry."
	case errors.Is(err, bootstrap.ErrPairingPlatformUnsupported):
		return "This enrollment command does not support this operating system. Create a new enrollment with Add machine and choose its command for this operating system."
	case errors.Is(err, config.ErrCredentialStoreUnavailable):
		return credentialStoreUnavailableMessage(runtime.GOOS)
	case errors.Is(err, bootstrap.ErrPairingExpired):
		return "The machine pairing expired. Create a new enrollment with Add machine and retry."
	case errors.Is(err, bootstrap.ErrInstallationUnavailable):
		return "This enrollment was already used or is no longer available. Create a new enrollment with Add machine and retry."
	case errors.Is(err, bootstrap.ErrResumeBinding):
		return "An unfinished earlier enrollment on this machine used a different enrollment. Run `pb reset` with this enrollment token file to discard it, then pair again."
	case errors.Is(err, bootstrap.ErrPairingDenied):
		return "The machine pairing was denied. Create a new enrollment with Add machine if this machine should be added."
	case errors.Is(err, bootstrap.ErrMachineNameTaken):
		return machineNameTakenMessage
	case errors.Is(err, bootstrap.ErrMachineOtherAccount):
		return otherAccountMessage
	}
	var refused *api.APIError
	if errors.As(err, &refused) && api.PlanLimitRefusal(refused.Status, refused.Code, nil) != nil {
		return refused.Message // the plan's limit, the way out and the Billing link
	}
	var request bootstrap.RequestError
	if errors.As(err, &request) {
		return fmt.Sprintf("Machine pairing request failed: %s. Check the server connection and retry pairing.", request.Error())
	}
	var stage *installationStageError
	if errors.As(err, &stage) && stage != nil {
		return stage.Error()
	}
	if message, ok := hostinstall.FailureMessage(err); ok {
		return "Paperboat installation failed: " + message + ". Run pb doctor, then retry."
	}
	// A step's authored failure wrapped by its caller ("initialize Paperboat CLI session: %w") still names the step.
	if message, ok := FailureMessage(err); ok {
		return message
	}
	return genericRuntimeFailure
}

const genericRuntimeFailure = "Paperboat host runtime command failed; run pb doctor, then retry."

// Integer-returning commands own their original failure before returning a
// native status to the outer CLI. The outer owner must not invent an exception.
func finishRuntimeCommand(ctx context.Context, operation string, output io.Writer, err error, code int) int {
	if err == nil {
		return code
	}
	serviceOperation := operation
	switch operation {
	case "bootstrap":
		operation = "pair"
	case "hostd", "worker", "session-owner", "run", "local-daemon-service":
		operation = "daemon"
	case "updated", "activate":
		operation = "update"
	case "purge":
		operation = "uninstall"
	default:
		operation = errorreport.Operation(operation)
	}
	outputFailed := false
	message := "pb: " + commandhint.Rewrite(runtimeFailureMessage(err))
	// A not-ready rollback is classified, but its caller says the failing step "is printed above": print it.
	// A pairing that fails without a classified message names its failing step and reason too: "host runtime command
	// failed" alone left the us-west-1 pair canary (2026-12-07) without a cause.
	if longRunningRuntimeService(serviceOperation) || serviceOperation == "bootstrap" && runtimeFailureMessage(err) == genericRuntimeFailure || serviceOperation == "service" && (runtimeFailureMessage(err) == genericRuntimeFailure || errors.Is(err, hostinstall.ErrUpdateNotReady)) {
		// Services run under the service manager with nobody to ask; the journal
		// is the only place their real cause can be found. The privileged install
		// step's caller says "its reason is printed above", so an unclassified
		// failure must print its cause there too (the same administrator).
		message += "\npb: cause: " + causetext.Text(err)
	}
	if _, writeErr := fmt.Fprintln(output, message); writeErr != nil {
		outputFailed = true
		if code == LegacyCarrierRunningExitCode {
			code = 1
		}
		err = runtimeFailure("host runtime command failed and its result could not be written", err, writeErr)
	}
	unowned := unreportedRuntimeFailure(err)
	fault := errorreport.ProjectFault(ctx, "paperboat-daemon", operation, "command", "command_failed", err)
	if unowned == nil {
		return code
	}
	if (code == LegacyCarrierRunningExitCode && !outputFailed && runtimeCausesOnly(err, hostinstall.ErrLegacyCarrierRunning)) || (code == 2 && !outputFailed) || (code == ServiceUsageExitCode && !outputFailed) || fault.Outcome == "canceled" || fault.Outcome == "rejected" || operation == "doctor" || !outputFailed && expectedRuntimeFailure(err) {
		observeRuntimeFailure(ctx, operation, err)
	} else {
		errorreport.Current().CaptureFailure(ctx, "paperboat-daemon", operation, "command", "unexpected_cli_failure", unowned)
	}
	return code
}

// Only a direct refusal proves that no independent failure changed installation
// state. Joined or wrapped failures retain the generic uncertain exit status.
func serviceFailureExitCode(err error) int {
	if errors.Is(err, service.ErrLifecycleRollbackIncomplete) {
		return RollbackIncompleteExitCode
	}
	if runtimeCausesOnly(err, hostinstall.ErrLegacyCarrierRunning) {
		return LegacyCarrierRunningExitCode
	}
	if _, busyTimeout := err.(*hostinstall.MaintenanceBusyTimeoutError); err == hostdproto.ErrMaintenanceBusy || busyTimeout {
		return MaintenanceBusyExitCode
	}
	if err == hostinstall.ErrUpdateVerificationFailed {
		return UpdateVerificationExitCode
	}
	if errors.Is(err, hostinstall.ErrInsufficientSpace) {
		return InsufficientSpaceExitCode
	}
	// Exit 79 tells the caller the previous version was restored: never when that restore did not finish.
	if hostinstall.RestoredNotReady(err) {
		return UpdateNotReadyExitCode
	}
	if errors.Is(err, hostinstall.ErrNoPendingInstallation) {
		return NoPendingInstallationExitCode
	}
	if errors.Is(err, machineguard.ErrTrustPending) {
		return TrustPendingExitCode
	}
	if _, usage := err.(serviceUsageError); usage {
		return ServiceUsageExitCode
	}
	return 1
}

// longRunningRuntimeService reports the commands that systemd or launchd starts.
func longRunningRuntimeService(operation string) bool {
	switch operation {
	case "hostd", "worker", "session-owner", "carrier", "updated":
		return true
	}
	return false
}

// machineNameTakenMessage: a container restarted with fresh state re-enrolls under its old name (its hostname).
const machineNameTakenMessage = "A machine with this name is already in your account. Pair with another name (pb pair --name <name>), " +
	"or remove the old machine with `pb machine revoke <name>`, then create a new enrollment and retry."

// credentialStoreUnavailableMessage names the fix for the platform's own credential store; Linux never shows keychain text.
func credentialStoreUnavailableMessage(goos string) string {
	switch goos {
	case "darwin":
		return "Paperboat could not use this account's credential store. On macOS over SSH the login keychain is locked: run `security unlock-keychain` first, or run this in the Mac's own Terminal, then retry."
	case "linux":
		return "Paperboat could not use this account's credential store. The desktop keyring (Secret Service) is locked or out of reach here: unlock it in the desktop session, or retry from a session without it, where Paperboat uses its protected file store."
	default:
		return "Paperboat could not use this account's credential store. Sign in to this computer's desktop session, then retry."
	}
}
