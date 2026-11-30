package main

import (
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/preview"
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
	commandRejectCustomUpdate
	commandRejectUpdateBusy
	commandRejectUpdateActivating
	commandRejectReleaseQuarantined
	commandRejectUpdateVerification
	commandRejectLegacyCarrierRunning
	commandRejectActivationPending
	commandRejectInboxDeclined
	commandRejectPreviewExpired
	commandRejectPreviewTimeout
	commandRejectPreviewDomainTimeout
	commandRejectConfigRepositoryEmpty
	commandRejectConfigRepositoryBranch
	commandRejectConfigRepositoryInvalid
	commandRejectConfigRepositoryUnavailable
	commandRejectConfigRepositoryCredentials
	commandRejectPrivateAccessNoPermission
	commandRejectPrivateAccessTeamOff
	commandRejectTeamReserved
	commandRejectTeamRequestInvalid
	commandRejectTeamSeatRequired
	commandRejectTermsNotAccepted
	commandRejectDaemonAccount
	commandRejectInspector
	commandRejectInsufficientSpace
	commandRejectUpdateNotReady
	commandRejectApproval
	commandRejectUpdaterRestarting
	commandRejectUpdateApprovalID
	commandRejectUpdateSource
	commandRejectDaemonDegraded
	commandRejectAdministrator
	commandRejectUpdateFlags
	commandRejectUpdateUnpaired
	commandRejectUpdatePlatform
	commandRejectHostLocalSendNoSession
	commandRejectMacRootInstall
	commandRejectPreviewAllowList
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
	return e.reason >= commandRejectDefaultSessionRename && e.reason <= commandRejectPreviewAllowList
}
func (e commandRejection) Error() string {
	switch e.reason {
	case commandRejectHostLocalSendNoSession:
		return "pb send could not start host-local delivery: this process runs with a Paperboat terminal's file delivery settings but outside a terminal session. Run pb send from a Paperboat terminal, or pass --session <id> of the terminal that should receive the file."
	case commandRejectMacRootInstall:
		return "On macOS, Paperboat installs for your own user, not root. Run `pb install`, `pb pair` and `pb update` (or the install command) as your normal macOS user without sudo; it asks for administrator approval when it needs it."
	case commandRejectPreviewExpired:
		return "The preview's time limit ended before it was ready. Retry with a longer --ttl; publishing can take up to a minute."
	case commandRejectPreviewTimeout:
		return "The preview did not become ready in time and was stopped. Retry; run pb doctor if this continues."
	case commandRejectPreviewAllowList:
		reason := ""
		if e.detail != "" {
			reason = " (server answer: " + e.detail + ")"
		}
		return "The --allow list could not be saved" + reason + ", so the preview was stopped. Nobody but you could open it. Run `pb login` if this computer is not signed in, then retry."
	case commandRejectPreviewDomainTimeout:
		return "The customer domain did not become ready. Verify the displayed DNS records and certificate status, then retry."
	case commandRejectConfigRepositoryEmpty:
		return "The config repository has no commits. Push an initial commit to its sync branch, then retry; config sync does not create the first commit."
	case commandRejectConfigRepositoryBranch:
		return "The config repository does not have the sync branch. Create that branch (or pick the repository's existing branch in the machine configuration), then retry."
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
	case commandRejectDaemonDegraded:
		var degraded *daemoncmd.DaemonDegraded
		if errors.As(e.cause, &degraded) {
			return degraded.Error()
		}
	case commandRejectAdministrator:
		var needed *localdaemon.AdministratorRequiredError
		if errors.As(e.cause, &needed) {
			return needed.Error()
		}
	case commandRejectApproval:
		var refusal *daemoncmd.ApprovalRefusal
		if errors.As(e.cause, &refusal) {
			return refusal.Error()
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
		return "close the terminal session before deleting its record."
	case commandRejectMissingServer:
		return "Paperboat server is not configured; set server_url or use --server."
	case commandRejectUpdateUnpaired:
		return "This machine is not paired. Run `pb pair <token>` with the enrollment token from the Paperboat dashboard, then retry."
	case commandRejectCustomUpdate:
		return "The installed Paperboat is a custom build, which cannot use official updates. To switch, run `pb update --force` (it may interrupt running work) or install an official bundle with `pb update --from <file.pb-update>`."
	case commandRejectLegacyCarrierRunning:
		return hostinstall.ErrLegacyCarrierRunning.Error()
	case commandRejectUpdateVerification:
		return "The official update could not be verified; the installed version is unchanged. Download a fresh official update bundle and retry. Force cannot bypass verification."
	case commandRejectUpdateNotReady:
		step := ""
		if e.detail != "" {
			step = " (failed step: " + e.detail + ")"
		}
		return "The new version did not become ready" + step + ", so the previous version was restored and nothing was changed. Run `pb doctor` for details, then try again."
	case commandRejectInsufficientSpace:
		return "There is not enough free disk space to stage the update. Free space on the disk that holds the Paperboat installation (often /usr/local or the system disk), then run the command again. Nothing was changed."
	case commandRejectActivationPending:
		return "An approved signed update owns installation recovery. Wait for its update service to finish, then retry; run pb doctor if this continues."
	case commandRejectUpdaterRestarting:
		return "The Paperboat updater is not answering. It restarts while an approved update activates, which takes about a minute; run `pb update status` again then. If it still fails, run `pb doctor`."
	case commandRejectUpdateApprovalID:
		return "The approval ID must be the 64-character ID that `pb update` prints after it downloads an update. Run `pb update` to download and review the current update, then install it with `pb update --approve <id>`."
	case commandRejectUpdateSource:
		message := "The update to install cannot be read"
		if e.detail != "" {
			message += " (" + e.detail + ")"
		}
		return message + ". --from takes the path of an executable, package or .pb-update bundle, or an HTTPS URL. Nothing was changed."
	case commandRejectUpdateFlags:
		return "--from and --approve cannot be used together: --from installs the file or URL you give it, --approve installs the update `pb update` already downloaded. Use one of them. Nothing was changed."
	case commandRejectUpdatePlatform:
		return "The official Paperboat release has no build for this platform (" + e.detail + ") yet, so there is no official update to save or install. Nothing was changed. Install a supplied build with `pb update --from <file>`."
	case commandRejectReleaseQuarantined:
		version := "This version"
		if e.detail != "" {
			version = "Version " + e.detail
		}
		return version + " was rolled back on this machine after a failed update, so it will not be installed again; a newer release will install normally."
	case commandRejectUpdateActivating:
		return e.detail
	case commandRejectUpdateBusy:
		if e.detail != "" {
			return "Paperboat is busy: " + e.detail + ". The installed version is unchanged."
		}
		return "Paperboat is busy; the installed version is unchanged. Wait for active work or another update to finish, then retry. Use --force only if you want to interrupt active sessions."
	case commandRejectNoninteractiveHome:
		return "pb requires a command or environment when used without an interactive terminal"
	}
	return "Paperboat could not finish the command. Check the current state before retrying."
}
func (e commandRejection) Unwrap() error { return e.cause }

// Is lets callers branch on the preview sentinel a preview refusal stands for.
func (e commandRejection) Is(target error) bool {
	switch e.reason {
	case commandRejectPreviewExpired:
		return target == preview.ErrLeaseExpired
	case commandRejectPreviewTimeout, commandRejectPreviewDomainTimeout:
		return target == servepkg.ErrPreviewReadinessTimeout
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

// rejectApprovalRefusal presents the daemon's reason for not approving a machine.
func rejectApprovalRefusal(err error) error {
	var refusal *daemoncmd.ApprovalRefusal
	if errors.As(err, &refusal) {
		return commandRejection{reason: commandRejectApproval, cause: err}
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

// rejectDaemonDegraded presents a service command that ended on a running but degraded daemon.
func rejectDaemonDegraded(err error) error {
	var degraded *daemoncmd.DaemonDegraded
	if errors.As(err, &degraded) {
		return commandRejection{reason: commandRejectDaemonDegraded, cause: err}
	}
	return err
}
