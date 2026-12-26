package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

type preparationStep uint8

const (
	prepareMachineRegistration preparationStep = iota + 1
	prepareInboxRegistration
	prepareMachineUser
	prepareMachineName
	prepareInboxPreservation
	prepareSelectedFile
	prepareOpenSSH
	prepareMachineNotAdded
	prepareDoctorRepair
	prepareConfigService
	prepareSSHConfiguration
	prepareSSHIdentity
	prepareSSHAgent
	prepareSSHTransport
	prepareSSHCertificate
	prepareSSHHostVerification
	prepareServiceStopped
	prepareSignedInNotAdded
	prepareInstallRunning
)

// Only finite local phases become public prose. The original error remains
// available to the invocation's diagnostic owner without formatting its data.
type commandPreparationFailure struct {
	step  preparationStep
	cause error
}

func (e commandPreparationFailure) Unwrap() error { return e.cause }
func (e commandPreparationFailure) Error() string {
	switch e.step {
	case prepareMachineRegistration:
		return "Paperboat could not read this machine's registration. Run `pb doctor`, then repair the state or run `pb setup`."
	case prepareMachineNotAdded:
		return "This computer has not been added to Paperboat yet. Run `pb login` (or `pb setup`) to add it, then retry."
	case prepareSignedInNotAdded:
		return "You are signed in, but this computer has not been added to Paperboat yet. Run `pb setup` to add it, then retry."
	case prepareServiceStopped:
		return "This computer's Paperboat service is not running. Run `pb daemon start` (or `pb doctor` to see why it stopped), then retry."
	case prepareInboxRegistration:
		return "Paperboat could not read the Inbox registration. Run `pb doctor`, then retry the Inbox command."
	case prepareMachineUser:
		return "Paperboat could not resolve the local operating-system user. Check the user account, then retry `pb setup`."
	case prepareMachineName:
		return "Paperboat could not resolve this machine's hostname. Check the operating-system hostname; for setup, pass --name."
	case prepareInboxPreservation:
		return "Paperboat could not verify Inbox preservation. Check the machine registration with `pb doctor`, then retry `pb uninstall`."
	case prepareOpenSSH:
		return "A supported OpenSSH client is unavailable. Install OpenSSH or repair its PATH entry, then retry `pb ssh doctor <machine>`."
	case prepareSSHConfiguration:
		return "Paperboat's managed OpenSSH configuration is not ready. ~/.ssh/config needs the line `Include ~/.ssh/paperboat_config # paperboat-managed-ssh-include-v1` at the top, below an empty line; put it back if it is missing, commented out or inside a Host block. Paperboat rewrites a missing ~/.ssh/paperboat_config while its service runs (`pb status`). Then retry `pb ssh doctor <machine>`."
	case prepareSSHIdentity:
		return "Paperboat's managed SSH key is not ready on this computer. Run `pb login` again, then retry `pb ssh doctor <machine>`."
	case prepareSSHAgent:
		return "Paperboat's SSH agent on this computer does not answer. Run `pb doctor` (the daemon may be stopped or restarting) or `pb login` again, then retry `pb ssh doctor <machine>`."
	case prepareSSHTransport:
		return "Paperboat could not open an SSH stream to the machine. Check that it is online with `pb ls`, then retry `pb ssh doctor <machine>`."
	case prepareSSHCertificate:
		return "Paperboat could not get an SSH certificate for the machine. Check `pb doctor` and your access to the machine, then retry `pb ssh doctor <machine>`."
	case prepareSSHHostVerification:
		return "The machine's SSH login check failed: its host key or the managed key setup is not ready. Wait a minute for a new or reinstalled machine, then retry `pb ssh doctor <machine>`."
	case prepareDoctorRepair:
		if errors.Is(e.cause, elevation.ErrElevationRestrictedJob) {
			return "Paperboat could not repair the installation: this terminal runs inside a restricted job (common in IDEs and CI) that can't start the administrator helper. Open a normal PowerShell window and run `pb doctor --repair` again."
		}
		if errors.Is(e.cause, elevation.ErrElevationDenied) {
			return "Paperboat could not repair the installation: administrator approval was not given. Run `pb doctor --repair` again and approve the Windows prompt."
		}
		// paperboatd's answer (e.g. its user child's exit code) is the service's own public wording, as every admin
		// refusal prints; any other cause stays private.
		detail := "the repair did not finish"
		var service *adminapi.Error
		if errors.As(e.cause, &service) {
			detail = "the Paperboat service answered: " + strings.TrimSuffix(strings.TrimSpace(service.Error()), ".")
		}
		return "Paperboat could not repair the installation: " + detail + ". Run `pb doctor` to see the current state, then retry `pb doctor --repair`."
	case prepareConfigService:
		if errors.Is(e.cause, elevation.ErrElevationRestrictedJob) {
			return "Paperboat could not start or stop the config sync service: this terminal runs inside a restricted job (common in IDEs and CI) that can't start the administrator helper. Open a normal PowerShell window and retry."
		}
		if errors.Is(e.cause, elevation.ErrElevationDenied) {
			return "Paperboat could not start or stop the config sync service: administrator approval was not given. Retry and approve the Windows prompt."
		}
		return "Paperboat could not start or stop the config sync service on this machine. Run `pb doctor` to see the current state, then retry."
	case prepareInstallRunning:
		return "Another Paperboat install, uninstall or update is running on this computer. Wait for it to finish, then retry `pb uninstall`."
	case prepareSelectedFile:
		return "A selected file or folder is unavailable. Check that it exists and is readable, then select it again."
	default:
		return "Paperboat could not prepare the command. Run `pb doctor`, then retry."
	}
}

type setupFailureError struct{ cause error }

func (e setupFailureError) Unwrap() error { return e.cause }
func (setupFailureError) Error() string {
	return "Machine setup did not finish. Some setup steps may have completed. Run `pb doctor`, then retry `pb setup` to resume."
}

type deliveredReceiptFailure struct{ causes []error }

func (deliveredReceiptFailure) Error() string {
	return "delivery completed, but receipt status could not be updated"
}

func (e deliveredReceiptFailure) Unwrap() []error { return e.causes }

func reportDeliveredReceiptFailure(ctx context.Context, writer io.Writer, jsonOutput bool, err error) {
	if err == nil {
		return
	}
	attemptObserved := errorreport.HTTPAttemptObserved(err)
	if jsonOutput {
		if !attemptObserved {
			errorreport.Current().ObserveFailure(ctx, "pb", "send", "control_request", "control_request_failed", err)
		}
		return
	}
	reference := supportref.FromContext(ctx)
	if !attemptObserved && reference == "" {
		reference = errorreport.ProjectFault(ctx, "pb", "send", "control_request", "control_request_failed", err).SupportReference
		ctx = supportref.WithContext(ctx, reference)
	}
	_, warningErr := fmt.Fprintf(writer, "Warning: delivery completed, but receipt status could not be updated. Inspect `pb send status` before retrying delivery. Support reference: %s.\n", reference)
	if attemptObserved && warningErr == nil {
		return
	}
	observationErr := err
	if warningErr != nil {
		causes := []error{err, warningErr}
		if attemptObserved {
			causes = []error{warningErr}
		}
		observationErr = deliveredReceiptFailure{causes: causes}
	}
	errorreport.Current().ObserveFailure(ctx, "pb", "send", "control_request", "control_request_failed", observationErr)
}
