package main

import (
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsbuild"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/browserterminal"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/cli/internal/localwait"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"github.com/pinksaucepasta/paperboat/shared/tunnelrouterules"
)

// boundedErrorWalk reports whether match holds for an error in the chain without trusting its shape: the
// walk is breadth-first and capped, so a self-referencing cause cannot hang the command (errors.Is and
// errors.As have no cycle guard).
func boundedErrorWalk(err error, match func(error) bool) bool {
	queue := []error{err}
	for visited := 0; len(queue) > 0 && visited < 64; visited++ {
		current := queue[0]
		queue = queue[1:]
		if current == nil {
			continue
		}
		if match(current) {
			return true
		}
		switch wrapped := current.(type) {
		case interface{ Unwrap() error }:
			queue = append(queue, wrapped.Unwrap())
		case interface{ Unwrap() []error }:
			queue = append(queue, wrapped.Unwrap()...)
		}
	}
	return false
}

// boundedBrowserLoginFailure finds a browserLoginFailure in an error chain with boundedErrorWalk.
func boundedBrowserLoginFailure(err error) (browserLoginFailure, bool) {
	var found browserLoginFailure
	ok := boundedErrorWalk(err, func(current error) bool {
		login, is := current.(browserLoginFailure)
		found = login
		return is
	})
	return found, ok
}

func commandFailureMessage(err error, failure commandFailure) string {
	if err == nil {
		return ""
	}
	// Before the generic local-service messages, which the cause underneath would otherwise choose.
	if answer, ok := localServiceAnswer(err); ok {
		return answer.Error()
	}
	var skew *machineVersionSkewError
	if boundedErrorWalk(err, func(e error) bool { v, ok := e.(*machineVersionSkewError); skew = v; return ok }) {
		return skew.message
	}
	if message := sshFailureMessage(err); message != "" {
		return message
	}
	if !localDaemonStopped(err) && boundedErrorWalk(err, func(leaf error) bool { return leaf == localapi.ErrTransportUnavailable }) {
		// The command never left this computer: its own Paperboat service is not answering. Say that instead of the generic
		// line.
		return localServiceUnavailableMessage
	}
	if failure.kind != commandCanceled && failure.kind != commandInteractiveCanceled && boundedErrorWalk(err, func(leaf error) bool { return leaf == localapi.ErrDaemonNotAnswering }) {
		// The service accepted the request but never answered: say so instead of the generic line.
		return localServiceNotAnsweringMessage
	}
	// A terminal whose access was withdrawn ends with the reason, not the generic message.
	var ended accessEndedError
	if boundedErrorWalk(err, func(e error) bool { v, ok := e.(accessEndedError); ended = v; return ok }) {
		return ended.Error()
	}
	if refusal, ok := err.(browserterminal.Refusal); ok {
		return refusal.Error()
	}
	// Linux and macOS register the service again from any command that needs the daemon. Windows needs
	// administrator rights for that, so its commands stop here and name the one that asks for them.
	if boundedErrorWalk(err, func(e error) bool { return e == localdaemon.ErrServiceNotInstalled }) && failure.kind != commandCanceled && failure.kind != commandInteractiveCanceled {
		return "The Paperboat background service is not installed. Run `" + hostruntimecmd.ServiceInstallFix() + "`, then retry."
	}
	if localDaemonStopped(err) && failure.kind != commandCanceled && failure.kind != commandInteractiveCanceled {
		return localDaemonStoppedSummary + " " + localDaemonStoppedRecovery
	}
	// A preparation step words these for its own command; every other command says what Windows refused.
	if _, worded := soleCommandOwner(err).(commandPreparationFailure); !worded && failure.kind != commandCanceled && failure.kind != commandInteractiveCanceled {
		if boundedErrorWalk(err, func(e error) bool { return e == elevation.ErrElevationRestrictedJob }) {
			return elevation.ErrElevationRestrictedJob.Error()
		}
		if boundedErrorWalk(err, func(e error) bool { return e == elevation.ErrElevationDenied }) {
			return "Windows administrator approval was not given. Run the command again and approve the Windows prompt."
		}
	}
	if boundedErrorWalk(err, func(e error) bool { return e == tunnellease.ErrOwnerSessionLeaseLimit }) {
		return temporarySessionLimitMessage
	}
	if boundedErrorWalk(err, func(e error) bool { return e == ErrTemporaryOwnerSessionUnavailable }) && failure.kind != commandCanceled && failure.kind != commandInteractiveCanceled {
		return "The local Paperboat service did not keep the tunnel open: it did not answer in time or is restarting. Retry; if this continues, run `pb doctor`."
	}
	if preference, ok := soleCommandOwner(err).(preferenceLoadFailure); ok {
		return preference.Error()
	}
	// A login that signed in but could not finish names its own recovery step; a transport cause
	// underneath must not replace it with a generic service message.
	if login, ok := boundedBrowserLoginFailure(err); ok && login.message != "" && failure.kind != commandCanceled && failure.kind != commandInteractiveCanceled {
		return login.message
	}
	var lost *api.ResponseLostError
	if failure.kind == commandOperational && errors.As(err, &lost) {
		return "The change was sent, but its answer was lost on the way back, so it may have been applied. " + responseLostRecovery
	}
	// A fixed sentence, no response content: the real cause must not vanish behind the generic text.
	if boundedErrorWalk(err, func(cause error) bool { return cause == api.ErrUnsafeTunnelResponse }) {
		return "This `pb` rejected an unexpected tunnel answer from the server. A change you made may have been applied: `pb tunnel list` shows it. Run `pb update`; if it keeps failing, run `pb doctor`."
	}
	var sshNotReady *sshTargetNotReadyError
	if failure.kind == commandRejected && errors.As(err, &sshNotReady) {
		return sshNotReady.Error()
	}
	var accessStep *accessMachineStepError
	if failure.kind == commandRejected && errors.As(err, &accessStep) {
		return accessStep.Error()
	}
	var refusedExecutable *hostinstall.SuppliedExecutableError
	if failure.kind == commandRejected && errors.As(err, &refusedExecutable) {
		return refusedExecutable.Error()
	}
	var unsupportedWindows *windowsbuild.UnsupportedWindowsError
	if failure.kind == commandRejected && errors.As(err, &unsupportedWindows) {
		return unsupportedWindows.Error()
	}
	var inWorkspaces *machineInWorkspacesError
	if failure.kind == commandRejected && errors.As(err, &inWorkspaces) {
		return inWorkspaces.Error()
	}
	if remote, ok := soleCommandOwner(err).(interface{ SupportReference() string }); ok && failure.kind == commandOperational && supportref.Valid(remote.SupportReference()) {
		return "The remote machine could not confirm terminal creation. Check `pb session list` before retrying; run `pb doctor` if this continues. Support reference: " + remote.SupportReference() + "."
	}
	if remote, ok := failure.owner.(interface{ windowsUninstallFailureOwnership() (string, bool) }); ok {
		if _, reported := remote.windowsUninstallFailureOwnership(); reported {
			return "The Windows uninstall helper could not confirm that removal finished. Check the installation before running `pb uninstall` again; run `pb doctor` if it keeps failing."
		}
		return failure.owner.Error()
	}
	const generic = "The command did not finish. Check the current state and try again; run `pb doctor` if it keeps failing."
	if failure.kind == commandRejected {
		if signInCredentialsMissing(err) {
			return "Paperboat sign-in credentials are unavailable. " + dashboardEnrollmentGuidance + " Then retry."
		}
		if rejected, ok := soleCommandOwner(err).(commandRejection); ok && rejected.valid() {
			return rejected.Error()
		}
	}
	if credentialStoreUnreadable(err) {
		return "Paperboat could not read this machine's sign-in from the system credential store. " + credentialStoreRecoveryFor(runtime.GOOS)
	}
	// The classifier's owner (a bounded walk; errors.Is never ends on a cyclic join) is the bare or the wrapped form.
	if gone, ok := failure.owner.(accessTunnelCauseError); failure.kind == commandOperational && (failure.owner == ErrAccessTunnelGone || ok && gone.classification == ErrAccessTunnelGone) {
		return accessTunnelGoneMessage
	}
	switch owned := soleCommandOwner(err).(type) {
	case accessTunnelCauseError:
		switch owned.classification {
		case ErrAccessTunnelAuthentication:
			return "Paperboat authentication is required. Sign in to Paperboat, then retry."
		case ErrAccessTunnelForbidden:
			statusText := ""
			if status, ok := owned.cause.(accessTunnelHTTPStatus); ok {
				statusText = fmt.Sprintf(" (HTTP %d)", status.status)
			}
			return "Private access was denied. Check that this account can access the tunnel and that it has a `tcp_private` route. Ask the tunnel owner to grant access if needed; add a route with `pb tunnel route add <tunnel> --name <name> --protocol tcp_private --to tcp://<host:port>` if one is missing, then try again" + statusText + "."
		case ErrAccessTunnelRuntimeRPCUnavailable:
			return "The installed Paperboat service does not support private TCP access. Update Paperboat, then retry."
		case ErrAccessTunnelUnavailable:
			return "Paperboat private access is unavailable. Check the local Paperboat service and target machine, then retry; run `pb doctor` if this continues."
		case ErrAccessTunnelInvalid:
			statusText := ""
			if status, ok := owned.cause.(accessTunnelHTTPStatus); ok {
				statusText = fmt.Sprintf(" (HTTP %d)", status.status)
			}
			return "The local Paperboat service gave an unexpected answer to the private access request. Run `pb update` so `pb` and the service match, then try again; run `pb doctor` if it keeps failing" + statusText + "."
		}
	case *envCommandFailure:
		return owned.Error()
	case *envHostRefreshFailure:
		return owned.Error()
	case *recordingFailure:
		return owned.Error()
	case *hostruntimecmd.CommandFailure:
		if owned.StillFinishing() {
			return owned.Error()
		}
		if message := owned.Error(); message != "" {
			return sentence(message) + " Check the current state and try again; run `pb doctor` if it keeps failing."
		}
	case setupFailureError:
		return owned.Error()
	case machineReplacementError:
		return owned.Error()
	case freshResetCleanupError:
		return owned.Error()
	case commandPreparationFailure:
		return owned.Error()
	}
	if cleanup, ok := soleCommandOwner(err).(uninstallCleanupError); ok {
		return cleanup.Error()
	}
	// A refused file keeps the local-files wording the user got when this was still reported as unexpected.
	if pathErr, ok := failure.owner.(*os.PathError); ok && failure.kind == commandRejected {
		return localFilesMessage(pathErr)
	}
	if failure.kind == commandUnexpected {
		if launch, ok := failure.owner.(managedssh.NativeLaunchError); ok {
			return nativeLaunchMessage(launch)
		}

		if pathErr, ok := failure.owner.(*os.PathError); ok {
			return localFilesMessage(pathErr)
		}
		if failure.owner == syscall.EACCES || failure.owner == syscall.EPERM {
			return "Paperboat does not have permission to use a local file or socket. Check permissions and run `pb doctor`, then try again."
		}
		return generic
	}
	owner := failure.owner
	if soleCommandOwner(err) == nil && failure.kind == commandRejected {
		return generic
	}
	if message, named := namedPeerTransportRefusal(owner, err); named {
		return message
	}
	if message := typedCommandOwnerMessage(owner, failure); message != "" {
		return message
	}
	if owner, ok := failure.owner.(jsonFailureExitCodeError); ok && owner.message != "" {
		return owner.message
	}
	switch failure.kind {
	case commandCanceled, commandInteractiveCanceled:
		return "Operation canceled."
	case commandUsage:
		return "The command arguments are invalid. Run `pb COMMAND --help` and retry."
	case commandDeadline:
		return "The operation timed out. Check the current state before retrying; run `pb doctor` if this continues."
	case commandNativeExit:
		return "The command exited with an error. Check its output above and try again."
	}
	switch failure.owner {
	case tunnelrouterules.ErrInvalid: // names the rule and what to change (the blocked header, the bad redirect)
		return err.Error()
	case localwait.ErrMachineNotFound:
		return "The selected machine was not found. Run `pb status` and select an available machine."
	case resolver.ErrMachineNotFound:
		return unknownMachineMessage(err)
	case resolver.ErrSharedSessionAuthority:
		return "The server offered this shared session with different access than the terminal role you were granted, so Paperboat refused to join. Update Paperboat, ask the owner to share it again, and retry; if this continues, run `pb doctor`."
	case resolver.ErrMachineAmbiguous:
		return "More than one machine has that name. Run `pb ls` and retry with the machine ID."
	case localwait.ErrMachineAmbiguous:
		return "The machine selection is ambiguous. Run `pb status` and retry with the machine ID."
	case localwait.ErrInvalid:
		return "The machine wait request is invalid. Run `pb wait --help` and retry."
	case tailnet.ErrAuthority, tailnet.ErrAdmission:
		return "The secure connection could not be established. Retry; if this continues, run `pb doctor`."
	case tunnel.ErrTransportLost:
		return "The terminal connection was lost and could not be restored. Retry `pb`; if this continues, run `pb doctor`."
	case api.ErrUnauthenticated:
		return "Your Paperboat session is no longer valid. " + dashboardEnrollmentGuidance + " Then retry."
	case config.ErrNoCredentials:
		return "Not signed in to Paperboat. " + dashboardEnrollmentGuidance + " Then retry."
	case config.ErrSecretNotFound:
		return "This computer is signed in, but not paired yet. Run `pb setup`, or copy the install command from Add machine in the console."
	}
	if message, ok := hostruntimecmd.FailureMessage(err); ok && failure.kind != commandOperational {
		return sentence(message) + " Check the current state and try again; run `pb doctor` if it keeps failing."
	}
	if failure.kind == commandOperational {
		if api.UntrustedCertificate(err) {
			if reason := api.UnreachableReason(err); reason != "" {
				return sentence(reason)
			}
		}
		return "Paperboat is unreachable. Check your network connection and retry; if the service is recovering, retry in a moment."
	}
	return generic
}

func typedCommandOwnerMessage(owner error, failure commandFailure) string {
	const generic = "The command did not finish. Check the current state and try again; run `pb doctor` if it keeps failing."
	switch owner := owner.(type) {
	case *adminclient.Refusal: // the service's or the escalation's own sentence
		return owner.Error()
	case usageError:
		return owner.Error()
	case unsupportedJSONOutputError:
		return "This command does not support JSON output. Run it without --json."
	case *api.APIError:
		if failure.apiCauseInvalid {
			return generic
		}
		if owner.Status == http.StatusUpgradeRequired && owner.Code == "update_required" {
			return owner.Error()
		}
		// A refused recipe token names why (replaced, expired, revoked), not a session to log in again.
		if owner.Status == http.StatusUnauthorized && !strings.HasPrefix(owner.Code, "recipe_") {
			return "Your Paperboat session is no longer valid. " + dashboardEnrollmentGuidance + " Then retry."
		}
		message := friendlyAPIError(owner)
		if owner.Code == "team_subscription_required" && owner.Status != http.StatusForbidden {
			message = ""
		}
		if message == "" {
			message = apiErrorFallback(owner)
		}
		message = sentence(message)
		if supportref.Valid(owner.SupportReference) {
			message += " Support reference: " + owner.SupportReference + "."
		}
		return message
	case *recordingFailure:
		return owner.Error()
	case *envHostRefreshFailure:
		return owner.Error()
	case *envCommandFailure:
		return owner.Error()
	case *localapi.RemoteError:
		if owner.Code == localapi.AuthenticationRequiredCode {
			return "Your Paperboat session is no longer valid. " + dashboardEnrollmentGuidance + " Then retry."
		}
		if owner.Code == "environment_unavailable" {
			return "Managed environment variables could not be delivered on the target. Check ENV delivery and retry."
		}
		if message := recordingRefusals[owner.Code]; message != "" {
			return message
		}
		if owner.Code == "terminal_session_limit_reached" || owner.Code == "exec_limit_reached" || localapi.Refusal(owner.Code) {
			return owner.Message
		}
		return localAPIFailureMessage(owner.Code)
	case *filetransfer.LimitError:
		return transferLimitMessage(owner)
	case destinationStorageFullError, destinationFileTooLargeError, destinationBusyError, destinationGoneError:
		return owner.Error()
	case *TunnelCreateExistingError:
		return "A tunnel with this name already exists; nothing was changed. Inspect it with `pb tunnel status <tunnel>`."
	case *TunnelCreateChangedError:
		if tunnelID := safeTunnelCreateTarget(owner.TunnelID); tunnelID != "" {
			if owner.Stage == tunnelViewerAllowStage {
				return fmt.Sprintf("Tunnel %s was created private, but saving its --allow list failed. Run the same command again to retry, or choose \"People I choose\" on the tunnel's page in the console.", tunnelID)
			}
			reason := ""
			if refused := (*api.APIError)(nil); errors.As(owner.Cause, &refused) {
				reason = " " + typedCommandOwnerMessage(refused, failure)
			}
			if recovery := safeTunnelCreateRecoveryCommand(tunnelID, owner.RecoveryCommand); recovery != "" {
				return fmt.Sprintf("Tunnel %s was created, but a later step failed; it was preserved.%s Recover with `%s`.", tunnelID, reason, recovery)
			}
			return fmt.Sprintf("Tunnel %s was created, but a later step failed; it was preserved.%s Inspect it with `pb tunnel status %s` before retrying.", tunnelID, reason, tunnelID)
		}
		return "The tunnel was created, but a later step failed; the tunnel was preserved. Inspect it with `pb tunnel status` using the tunnel ID shown in the command output before retrying."
	case *TunnelOperationOutcomeError:
		return "The tunnel change did not finish. Check `pb tunnel status <tunnel>` before trying again."
	case *TunnelOperationWaitTimeoutError:
		return "The wait for the tunnel operation timed out. The operation remains active; inspect it with `pb tunnel status <tunnel>`."
	}
	return ""
}

// localAPIFailureMessage says which side is not ready for a local-service failure, from the
// daemon's authored code. An unlisted code is named in the message, so the step that failed is
// never hidden; the code is an authored constant, shown only when it has that shape.
func localAPIFailureMessage(code string) string {
	switch code {
	case "peer_transport_unavailable":
		return peerTransportUnavailableMessage("")
	case "terminal_service_unavailable":
		return "The machine's terminal service isn't responding. Retry; run `pb doctor` if this continues."
	case "peer_stream_unavailable":
		return "The target machine was reached but did not open the connection. Its Paperboat service may still be starting, or it has not accepted this machine yet. Retry in a minute; run `pb doctor` if this continues."
	case "exec_cwd_unavailable":
		return "The working directory given with --cwd does not exist on the target machine or is outside its workspace (its home directory). Nothing was run. Use a directory inside the workspace, or leave --cwd out."
	case "credential_expired":
		return "The access Paperboat issued for this connection expired before it could be used. This machine's clock may be far off and not yet corrected; run `pb doctor` to see the clock offset, fix the system clock, then retry."
	case "inventory_unavailable", "snapshot_unavailable", "observation_unavailable", "relay_inventory_unavailable":
		return "The local Paperboat service is still starting or syncing its machine list. Wait a few seconds and retry; check `pb status`."
	}
	step := ""
	if localAPICodeShape.MatchString(code) {
		step = " (step: " + code + ")"
	}
	return "The local Paperboat service could not complete the request" + step + ". Check `pb status` for the local service and the target, then retry; run `pb doctor` if this continues."
}

// localAPIFailureRecovery is the next step for the codes localAPIFailureMessage names, for --json.
// Each is a retryable "not ready yet" in which nothing ran.
func localAPIFailureRecovery(code string) (string, bool) {
	switch code {
	case "peer_transport_unavailable":
		return "Check that the target machine's Runtime is ready in `pb status`, then retry.", true
	case "terminal_service_unavailable":
		return "Retry; run `pb doctor` if the target machine's terminal service still isn't responding.", true
	case "peer_stream_unavailable":
		return "Retry in a minute; run `pb doctor` if this continues.", true
	case "credential_expired":
		return "Run `pb doctor` to see the clock offset, fix the system clock, then retry.", true
	case "inventory_unavailable", "snapshot_unavailable", "observation_unavailable", "relay_inventory_unavailable":
		return "Wait a few seconds for the local service to finish starting, then retry; check `pb status`.", true
	}
	return "", false
}

var localAPICodeShape = lazyre.New(`^[a-z][a-z0-9_]{0,63}$`)

// transferLimitMessage says which transfer limit a send exceeded and by how much. Nothing was sent.
func transferLimitMessage(limit *filetransfer.LimitError) string {
	if limit.Scope != filetransfer.LimitBatchFiles && limit.Limit == api.AutomaticTransferLimit {
		return fmt.Sprintf("This transfer is %s. Automatic sends up to 2 GB. Use --unlimited to send directly or through your own relay. Nothing was sent.", transferGigabytes(limit.Value, limit.Limit))
	}
	switch limit.Scope {
	case filetransfer.LimitBatchFiles:
		return fmt.Sprintf("That is %d files and one send takes at most %d. Send them in smaller groups; nothing was sent.", limit.Value, limit.Limit)
	case filetransfer.LimitBatchBytes:
		return fmt.Sprintf("Those files total %s and one send takes at most %s. Send them in smaller groups; nothing was sent.", transferSize(limit.Value), transferSize(limit.Limit))
	}
	return fmt.Sprintf("%s is %s and a single file can be at most %s. Nothing was sent.", limit.Name, transferSize(limit.Value), transferSize(limit.Limit))
}

// transferGigabytes is a size in decimal gigabytes, as the Automatic bound (2 GB = 2,000,000,000 bytes) is stated.
// A size just over the bound would round down to the bound ("2.0 GB" refused for a 2 GB limit), so it is stated in bytes.
func transferGigabytes(bytes, limit int64) string {
	text := fmt.Sprintf("%.1f GB", float64(bytes)/1e9)
	if bytes > limit && fmt.Sprintf("%.1f", float64(bytes)/1e9) <= fmt.Sprintf("%.1f", float64(limit)/1e9) {
		return fmt.Sprintf("%d bytes", bytes)
	}
	return text
}

func transferSize(bytes int64) string {
	const mib = 1 << 20
	if bytes >= mib {
		if bytes%mib == 0 {
			return fmt.Sprintf("%d MiB", bytes/mib)
		}
		return fmt.Sprintf("%.1f MiB", float64(bytes)/mib)
	}
	return fmt.Sprintf("%d bytes", bytes)
}

// responseLostRecovery is the next step after a change whose answer was lost.
const responseLostRecovery = "Check the current state with the matching list or status command (for example `pb team list` or `pb ls`) before retrying."

const accessTunnelGoneMessage = "The private access session ended (its route was removed or the local Paperboat service stopped hearing from this command). Run the command again to open a new one."

// sshFailureMessage is an SSH refusal or dial failure in pb's own words. soleCommandOwner bounds the walk.
func sshFailureMessage(err error) string {
	switch owner := soleCommandOwner(err).(type) {
	case *managedssh.RefusedError, *sshDialError:
		return owner.Error()
	}
	if soleCommandOwner(err) == managedssh.ErrSSHServerClosed {
		return managedssh.ErrSSHServerClosed.Error()
	}
	var unsafePath *managedssh.UnsafeSSHPathError
	if boundedErrorWalk(err, func(e error) bool { found, ok := e.(*managedssh.UnsafeSSHPathError); unsafePath = found; return ok }) {
		return unsafePath.Error()
	}
	// Windows runs ssh.exe against a local connection pb opens for it; each step that can fail there is named.
	for step, text := range map[error]string{
		managedssh.ErrSSHLoopbackAccept:        "the OpenSSH client did not connect to it in time",
		managedssh.ErrSSHLoopbackProcessExited: "the OpenSSH client exited before connecting to it",
		managedssh.ErrSSHLoopbackOwner:         "another program connected to it instead of the OpenSSH client",
		managedssh.ErrSSHLoopbackShutdown:      "the OpenSSH client did not exit after the session ended and was stopped",
	} {
		if boundedErrorWalk(err, func(e error) bool { return e == step }) {
			return "Paperboat opened a local connection for the OpenSSH client (ssh.exe), but " + text + ". Retry; run `pb ssh doctor <machine>` if this continues."
		}
	}
	return ""
}

// nativeLaunchMessage names the tool that could not start and, when the system says it does not exist, that it is
// missing.
func nativeLaunchMessage(launch managedssh.NativeLaunchError) string {
	var missing *exec.Error
	if errors.As(launch.Err, &missing) && errors.Is(missing.Err, exec.ErrNotFound) {
		tool := strings.TrimSuffix(filepath.Base(missing.Name), ".exe")
		return fmt.Sprintf("%s was not found on this computer, so this command cannot run. Install %s (or use pb scp or pb sftp, which Paperboat can run with the tools Windows, macOS and Linux ship), then retry; run `pb ssh doctor <machine>` to check SSH setup.", tool, tool)
	}
	return "The native SSH or transfer tool could not start. Check that the required tool is installed and executable, then retry; run `pb ssh doctor <machine>` to check SSH setup."
}

// temporarySessionLimitMessage names the limit the local service hit: temporary tunnels this computer keeps open (the daemon's own
// cap, separate from the plan limit the server enforces), so a user at the cap is not told the service is restarting.
const temporarySessionLimitMessage = "This computer has reached its limit of open temporary tunnels. Stop one with `pb tunnel delete <tunnel>`, then try again."

// Commands that `pb exec` runs on a Mac have no login session, so the login keychain reads as locked to them.
const credentialStoreRecovery = "On macOS the login keychain is locked or out of reach here (commands run by `pb exec` cannot use it): run the command in the Mac's own Terminal or in an SSH session whose keychain is unlocked (`security unlock-keychain`)."

// credentialStoreRecoveryFor names the platform's own recovery; Linux never shows keychain text.
func credentialStoreRecoveryFor(goos string) string {
	switch goos {
	case "darwin":
		return credentialStoreRecovery
	case "linux":
		return "The desktop keyring (Secret Service) is locked or out of reach here: unlock it in the desktop session, then retry."
	default:
		return "Sign in to this computer's desktop session, then retry."
	}
}

func credentialStoreUnreadable(err error) bool {
	if _, ok := soleCommandOwner(err).(*sessionauth.CredentialFailure); !ok {
		return false
	}
	found := false
	return onlyEnvironmentFailureLeaves(err, func(leaf error) bool {
		found = found || leaf == config.ErrCredentialStoreUnavailable
		return true
	}) && found
}

func localFilesMessage(err *os.PathError) string {
	detail := ""
	if failure := localPathFailure(err); failure != "" {
		detail = " (" + failure + ")"
	}
	return "Paperboat could not access local files" + detail + ". Check file permissions and the local Paperboat service, then retry; run `pb doctor` if this continues."
}

// localPathFailure names a file failure's operation, path and cause only inside Paperboat's system locations.
func localPathFailure(err *os.PathError) string {
	if err.Err == nil || strings.Contains(err.Path, "..") {
		return ""
	}
	for _, root := range []string{"/usr/local/libexec/paperboat", "/var/lib/paperboat", "/run/paperboat", "/Library/Application Support/Paperboat"} {
		if err.Path == root || strings.HasPrefix(err.Path, root+"/") || strings.HasPrefix(err.Path, root+"-") {
			return err.Op + " " + err.Path + ": " + err.Err.Error()
		}
	}
	return ""
}

const localServiceNotAnsweringMessage = "This computer's Paperboat service did not answer in time. Run `pb doctor` to see why, then retry."

const localServiceUnavailableMessage = "This computer's Paperboat service is not running, so the command could not be sent. Run `pb login` to start it (or `pb doctor` to see why it stopped), then retry."

// signInCredentialsMissing reports a command that failed only because this computer has no readable sign-in.
func signInCredentialsMissing(err error) bool {
	_, accountCredentials := soleCommandOwner(err).(*sessionauth.CredentialFailure)
	return accountCredentials && onlyEnvironmentFailureLeaves(err, func(leaf error) bool {
		return leaf == config.ErrSecretNotFound || leaf == config.ErrNoCredentials
	})
}
