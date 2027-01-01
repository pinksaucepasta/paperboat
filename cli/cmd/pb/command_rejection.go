package main

import (
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	servepkg "github.com/pinksaucepasta/paperboat/cli/internal/serve"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"reflect"
)

type commandRejectionReason uint8

const (
	commandRejectDefaultSessionRename commandRejectionReason = iota + 1
	commandRejectDefaultSessionDelete
	commandRejectOpenSessionDelete
	commandRejectMissingServer
	commandRejectNoninteractiveHome
	commandRejectUpdateVerification
	commandRejectActivationPending
	commandRejectInboxDeclined
	commandRejectTemporaryExpired
	commandRejectTemporaryTimeout
	commandRejectTemporaryDomainTimeout
	commandRejectTemporaryStopped
	commandRejectConfigRepositoryEmpty
	commandRejectConfigRepositoryBranch
	commandRejectConfigRepositoryInvalid
	commandRejectConfigRepositoryUnavailable
	commandRejectConfigRepositoryCredentials
	commandRejectPrivateAccessNoPermission
	commandRejectPrivateAccessTeamOff
	commandRejectPrivateAccessPortBlocked
	commandRejectTeamReserved
	commandRejectTeamRequestInvalid
	commandRejectTeamSeatRequired
	commandRejectTermsNotAccepted
	commandRejectDaemonAccount
	commandRejectInspector
	commandRejectUpdateSource
	commandRejectCustomUpdate
	commandRejectAdministrator
	commandRejectUpdatePlatform
	commandRejectHostLocalSendNoSession
	commandRejectTemporaryAllowList
)

// commandRejection describes a command-owned refusal. Its
// finite reason controls presentation; an optional original cause still
// participates in command classification and can outrank the refusal.
type commandRejection struct {
	reason commandRejectionReason
	cause  error
	// detail is shown in the message but never classified: a cause is walked and its unknown
	// leaves outrank the refusal.
	detail string
}

func (e commandRejection) valid() bool {
	return e.reason >= commandRejectDefaultSessionRename && e.reason <= commandRejectTemporaryAllowList
}
func (e commandRejection) Error() string {
	switch e.reason {
	case commandRejectHostLocalSendNoSession:
		return "pb send could not start host-local delivery: this process runs with a Paperboat terminal's file delivery settings but outside a terminal session. Run pb send from a Paperboat terminal, or pass --session <id> of the terminal that should receive the file."
	case commandRejectTemporaryExpired:
		return "The temporary tunnel's time limit ended before it was ready. Retry with a longer --ttl; publishing can take up to a minute."
	case commandRejectTemporaryTimeout:
		return "The tunnel did not become ready in time and was stopped. Retry; run pb doctor if this continues."
	case commandRejectTemporaryStopped:
		return "The tunnel was stopped from somewhere else or lost its connection for too long, so its link no longer works. Run the command again for a new link."
	case commandRejectTemporaryAllowList:
		reason := ""
		if e.detail != "" {
			reason = " (server answer: " + e.detail + ")"
		}
		return "The --allow list could not be saved" + reason + ", so the tunnel was stopped. Nobody but you could open it. Run `pb login` if this computer is not signed in, then retry."
	case commandRejectTemporaryDomainTimeout:
		return "The customer domain did not become ready. Verify the displayed DNS records and certificate status, then retry."
	case commandRejectConfigRepositoryEmpty:
		return "The config repository has no commits. Push an initial commit to its branch " + e.detail + ", then retry; config sync does not create the first commit."
	case commandRejectConfigRepositoryBranch:
		return "The config repository has no branch " + e.detail + ", the one it is connected with. Create that branch, or connect the repository with the branch it has: `pb config repository connect <address> --branch <name>`. Then retry."
	case commandRejectConfigRepositoryInvalid:
		return "The config repository could not be read. Check that it exists and that its saved credentials still work; a local repository must be a bare Git repository at a path without symbolic links. Then retry."
	case commandRejectConfigRepositoryUnavailable:
		return "This machine cannot reach the config repository. A local repository exists only on the machine that holds its path; connect a repository this machine can reach (an SSH or HTTPS URL, or a mounted path), then retry."
	case commandRejectConfigRepositoryCredentials:
		return "This machine has no usable credentials for the config repository. Save them with `pb config repository credentials set <repository> --file <profile>`, then retry."
	case commandRejectPrivateAccessNoPermission:
		return "You do not have private access to this machine in this team. Ask a team owner or admin to give you its private_access permission."
	case commandRejectPrivateAccessTeamOff:
		return "Private access is turned off for this team, so its machines' ports are not reachable. A team owner or admin can turn it on in the team settings."
	case commandRejectPrivateAccessPortBlocked:
		return e.detail
	case commandRejectTeamReserved:
		return "That team name is already reserved. Choose another name, or run the original `pb team create` command again to reuse its payment."
	case commandRejectTeamRequestInvalid:
		return "The server rejected the team request. Use an available team name, a seat count within the allowed range and a month or year interval."
	case commandRejectTeamSeatRequired:
		return "No free seat: every purchased seat is used or held by a pending invitation. Cancel a pending invitation (`pb team cancel-invite`) or add a seat in the console, then try again."
	case commandRejectTermsNotAccepted:
		return "Paying needs your agreement to the terms: \"" + e.detail + "\" To agree and continue, run the command again with --accept-terms."
	case commandRejectDaemonAccount:
		var mismatch daemoncmd.ErrDaemonAccountMismatch
		if errors.As(e.cause, &mismatch) {
			return mismatch.Error()
		}
	case commandRejectAdministrator:
		var needed *localdaemon.AdministratorRequiredError
		if errors.As(e.cause, &needed) {
			return needed.Error()
		}
	case commandRejectInspector:
		var daemonErr *inspectorDaemonError
		if errors.As(e.cause, &daemonErr) {
			return daemonErr.Error()
		}
	case commandRejectInboxDeclined:
		return "The recipient declined this transfer. Contact them before sending again."
	case commandRejectDefaultSessionRename:
		return "The default session cannot be renamed. Select another session."
	case commandRejectDefaultSessionDelete:
		return "The default session cannot be deleted. Select another closed session."
	case commandRejectOpenSessionDelete:
		return "Close the terminal session first with `pb session close <machine> <session>`, then delete it."
	case commandRejectMissingServer:
		return "Paperboat server is not configured; set server_url or use --server."
	case commandRejectUpdateVerification:
		return "The official update could not be verified; the installed version is unchanged. Download a fresh official update bundle and retry. Force cannot bypass verification."
	case commandRejectActivationPending:
		return "An approved signed update owns installation recovery. Wait for its update service to finish, then retry; run pb doctor if this continues."
	case commandRejectUpdateSource:
		message := "The update to install cannot be read"
		if e.detail != "" {
			message += " (" + e.detail + ")"
		}
		return message + ". --from takes the path of a pb executable or .pb-update bundle on this computer; a URL is not accepted, download the file first. Nothing was changed."
	case commandRejectCustomUpdate:
		return "This is a custom build with no official release source, so it cannot check for or install official updates. Install an official build, or a supplied one with `pb update --from <file>`."
	case commandRejectUpdatePlatform:
		return "The official Paperboat release has no build for this platform (" + e.detail + ") yet, so there is no official update to check, save or install. Nothing was changed. Install a supplied build with `pb update --from <file>`."
	case commandRejectNoninteractiveHome:
		return "pb requires a command or machine when used without an interactive terminal"
	}
	return "The command did not finish. Check the current state and try again."
}
func (e commandRejection) Unwrap() error { return e.cause }

// Is lets callers branch on the temporary tunnel sentinel a temporary tunnel refusal stands for.
func (e commandRejection) Is(target error) bool {
	switch e.reason {
	case commandRejectTemporaryExpired:
		return target == tunnellease.ErrLeaseExpired
	case commandRejectTemporaryTimeout, commandRejectTemporaryDomainTimeout:
		return target == servepkg.ErrLeaseReadinessTimeout
	}
	return false
}

// API response status is supporting metadata, not permission to ignore an
// independently preserved decoder/read failure. This proof is limited to the
// private body-free status cause emitted by the API transport boundary.
func commandAPIStatusMetadataOnly(err error, status int) (pure bool) {
	defer func() {
		if recover() != nil {
			pure = false
		}
	}()
	remaining := 32
	var visit func(error) bool
	visit = func(current error) bool {
		if current == nil || remaining == 0 {
			return false
		}
		remaining--
		value := reflect.ValueOf(current)
		switch value.Kind() {
		case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan, reflect.Interface:
			if value.IsNil() {
				return false
			}
		}
		if joined, ok := current.(interface{ Unwrap() []error }); ok {
			children := joined.Unwrap()
			if len(children) == 0 || len(children) > remaining {
				return false
			}
			for _, child := range children {
				if !visit(child) {
					return false
				}
			}
			return true
		}
		if unary, ok := current.(interface{ Unwrap() error }); ok {
			return visit(unary.Unwrap())
		}
		metadata, ok := current.(interface{ DiagnosticStatus() int })
		return ok && status >= 400 && status <= 599 && metadata.DiagnosticStatus() == status
	}
	return visit(err)
}

func signedActivationPending(err error) bool {
	if err == hostinstall.ErrSignedUpdatePending {
		return true
	}
	remote, ok := err.(*elevation.RemoteError)
	return ok && remote != nil && remote.Code == "activation_pending"
}

// rejectDaemonAccount presents the local service's account refusal as a command-owned rejection.
func rejectDaemonAccount(err error) error {
	var mismatch daemoncmd.ErrDaemonAccountMismatch
	if errors.As(err, &mismatch) {
		return commandRejection{reason: commandRejectDaemonAccount, cause: err}
	}
	return err
}

// rejectAdministratorRequired presents a service action that needed administrator rights it did not get.
func rejectAdministratorRequired(err error) error {
	var needed *localdaemon.AdministratorRequiredError
	if errors.As(err, &needed) {
		return commandRejection{reason: commandRejectAdministrator, cause: err}
	}
	return err
}
