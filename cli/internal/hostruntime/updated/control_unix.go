//go:build darwin || linux

package updated

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/candidateoutput"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updateflow"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workerupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/ospeer"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

var ErrRecoveryState = errors.New("update recovery state cannot be read; update completion is unknown; retry status after recovery")

type controlServer struct {
	socketPath    string
	uid           int
	gid           int
	invoke        func(context.Context, string) (ControlResponse, error) // legacy test seam
	invokeRequest func(context.Context, ControlRequest) (ControlResponse, error)
	afterResponse func(ControlRequest, ControlResponse)
}

func (s *controlServer) listen() (*net.UnixListener, error) {
	if !filepath.IsAbs(s.socketPath) || !validUnixWorkerIdentity(s.uid, s.gid) || s.invoke == nil && s.invokeRequest == nil {
		return nil, ErrInvalidConfig
	}
	directory := filepath.Dir(s.socketPath)
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o755 {
		return nil, ErrInvalidConfig
	}
	if owner, ok := info.Sys().(*syscall.Stat_t); !ok || !usermode.TrustedOwner(owner.Uid) {
		return nil, ErrInvalidConfig
	}
	if info, err := os.Lstat(s.socketPath); err == nil {
		if info.Mode()&os.ModeSocket == 0 || info.Mode()&os.ModeSymlink != 0 {
			return nil, ErrInvalidConfig
		}
		if err := os.Remove(s.socketPath); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: s.socketPath, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chown(s.socketPath, s.uid, s.gid); err != nil {
		_ = listener.Close()
		return nil, err
	}
	if err := os.Chmod(s.socketPath, 0o600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	return listener, nil
}

// serve deliberately treats malformed or unauthorized requests as local
// caller failures. They cannot take down the mandatory scheduler.
func (s *controlServer) serve(ctx context.Context, listener *net.UnixListener) {
	defer safego.Report()
	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()
	for {
		connection, err := listener.AcceptUnix()
		if err != nil {
			return
		}
		go func(connection *net.UnixConn) {
			defer safego.Report()
			defer connection.Close()
			_ = s.handle(connection)
		}(connection)
	}
}

func (s *controlServer) handle(connection *net.UnixConn) error {
	identity, err := ospeer.Get(connection)
	if err != nil || identity.UID != s.uid {
		return ErrControlDenied
	}
	_ = connection.SetDeadline(time.Now().Add(controlRequestReadTimeout))
	decoder := json.NewDecoder(io.LimitReader(connection, 4<<10))
	decoder.DisallowUnknownFields()
	var request ControlRequest
	if err := decoder.Decode(&request); err != nil {
		return s.respond(connection, ControlResponse{Schema: ControlProtocolV1, Status: "error", ErrorCode: "invalid_request"})
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF || request.Schema != ControlProtocolV1 || !validControlRequest(request) {
		return s.respond(connection, ControlResponse{Schema: ControlProtocolV1, Status: "error", ErrorCode: "invalid_request"})
	}
	budget := controlOperationTimeout(request.Operation)
	_ = connection.SetDeadline(time.Now().Add(budget))
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	var response ControlResponse
	var invokeErr error
	if s.invokeRequest != nil {
		response, invokeErr = s.invokeRequest(ctx, request)
	} else {
		response, invokeErr = s.invoke(ctx, request.Operation)
	}
	if invokeErr != nil {
		response.Schema = ControlProtocolV1
		response.Status = "error"
		response.ErrorCode = controlErrorCode(invokeErr)
		response.ErrorMessage = boundedControlErrorMessage(invokeErr)
	}
	if err := s.respond(connection, response); err != nil {
		return err
	}
	// Finish the response stream before a successful update can replace this
	// process image. The client validates EOF to reject appended control data,
	// so closing only the write half gives it a complete response while the
	// server retains the connection long enough to schedule the handoff.
	if err := connection.CloseWrite(); err != nil {
		return err
	}
	if s.afterResponse != nil {
		s.afterResponse(request, response)
	}
	return nil
}

// checkWhileEnrollmentPending answers `pb update check` before enrollment commits. A check reads only the signed public
// release metadata and never touches the installed slot, so it needs no pairing (prior art: `tailscale update` needs no login,
// ~/ref/tailscale/cmd/tailscale/cli/update.go and clientupdate/clientupdate.go). Download and install stay fenced: they would change the
// slot the enrollment commit verifies; `pb update` then installs the signed release bundle through the supplied-install
// transaction, which keeps the enrollment pending and re-points it at the new slot.
func (s *Service) checkWhileEnrollmentPending(ctx context.Context) (ControlResponse, error) {
	response := ControlResponse{Schema: ControlProtocolV1, Status: "ok", Observation: s.Snapshot(), UpdaterVersion: buildinfo.Version, Pending: true}
	result, err := s.Check(ctx)
	response.Version = result.Version
	return response, err
}

func controlErrorCode(err error) string {
	switch {
	case errors.Is(err, ErrInstallationPending):
		return "installation_pending"
	case errors.Is(err, ErrCustomInstallation):
		return "custom_installation"
	case errors.Is(err, workerupdate.ErrQuarantined):
		return "release_quarantined"
	case errors.Is(err, ErrActivationPending):
		return "activation_pending"
	case errors.Is(err, ErrApprovalRequired), errors.Is(err, workerupdate.ErrApprovalRequired):
		return "approval_required"
	case errors.Is(err, ErrCandidateChanged), errors.Is(err, workerupdate.ErrPreparedCandidate):
		return "candidate_changed"
	case errors.As(err, new(*autoupdate.ActiveTerminalSessionsError)):
		return autoupdate.BlockedActiveTerminalSessions
	case errors.Is(err, ErrUnavailable):
		return "activation_unavailable"
	case errors.Is(err, ErrRecoveryState), errors.Is(err, workerupdate.ErrBlocked):
		return "recovery_required"
	case errors.Is(err, workerupdate.ErrInvalidRelease):
		return "release_not_found"
	default:
		return "update_failed"
	}
}

func (s *controlServer) respond(writer io.Writer, response ControlResponse) error {
	if response.Schema == "" {
		response.Schema = ControlProtocolV1
	}
	if response.Status == "" {
		response.Status = "ok"
	}
	return json.NewEncoder(writer).Encode(response)
}

func (s *Service) controlRequestWithRequest(ctx context.Context, request ControlRequest) (ControlResponse, error) {
	if request.Operation == "session-owner-start" {
		return startSessionOwner(ctx, &s.controlMu, s.config.SessionOwners, request.Generation)
	}
	if err := s.requireCommittedSource(); err != nil {
		if errors.Is(err, ErrInstallationPending) {
			if s.config.Active.LocalSource != nil && s.config.Active.LocalSource.Distribution == installsource.Custom && (request.Operation == "check" || request.Operation == "download" || request.Operation == "install") {
				return ControlResponse{}, ErrCustomInstallation
			}
			if request.Operation == "check" {
				return s.checkWhileEnrollmentPending(ctx)
			}
		}
		response := ControlResponse{Schema: ControlProtocolV1, Status: "ok", Pending: errors.Is(err, ErrInstallationPending), UpdaterVersion: buildinfo.Version}
		if response.Pending && request.Operation == "status" {
			// The journal names the target while the pending source cannot vouch for the active version. A
			// journal that cannot be read keeps the bare response: this status only reports readiness.
			if state, stateErr := s.currentManager().TransactionState(); stateErr == nil {
				state.ActiveVersion, state.ActiveDigest, state.ActiveLength = "", "", 0
				// The pending install's own source (an unpaired machine's): lets a second install of it be a no-op.
				state.ActiveSource = s.config.Active.LocalSource
				response.Transaction = state
			}
			s.markActivating(&response)
			return response, nil
		}
		return response, err
	}
	if s.config.Active.LocalSource != nil && s.config.Active.LocalSource.Distribution == installsource.Custom && (request.Operation == "check" || request.Operation == "download" || request.Operation == "install" || request.Operation == "settings" && request.Settings != nil && request.Settings.Enabled) {
		return ControlResponse{}, ErrCustomInstallation
	}
	switch request.Operation {
	case "settings":
		// No controlMu: settings are one atomic file, and the automatic check re-reads them before it installs.
		// Behind the lock, a settings read or change timed out ("unreachable") while a check downloaded a release.
		previous, previousErr := machineUpdateSettings(s.config.StateRoot, s.config.AutomaticUpdates, nil)
		settings, err := machineUpdateSettings(s.config.StateRoot, s.config.AutomaticUpdates, request.Settings)
		if err != nil {
			return ControlResponse{}, err
		}
		if s.config.Active.LocalSource != nil && s.config.Active.LocalSource.Distribution == installsource.Custom {
			settings.Enabled = false
		}
		if request.Settings != nil {
			anchorMaintenanceWindow(s.config.StateRoot, previous, previousErr == nil, settings, s.activeDigest(), time.Now())
			s.scheduler.Wake()
		}
		response := ControlResponse{Schema: ControlProtocolV1, Status: "ok", Settings: &settings}
		if settings.Enabled {
			response.NextMaintenanceAt = settings.NextMaintenance(time.Now())
		}
		return response, nil
	case "status":
		response := ControlResponse{Schema: ControlProtocolV1, Status: "ok", Observation: s.Snapshot(), UpdaterVersion: buildinfo.Version}
		response.Version = s.currentManager().ActiveVersion()
		err := s.populateControlState(&response)
		if s.config.LoadInstalledSource != nil {
			response.Version = response.Transaction.ActiveVersion
		} else if response.Transaction.ActiveVersion != "" {
			response.Version = response.Transaction.ActiveVersion
		}
		return response, err
	case "check":
		response := ControlResponse{Schema: ControlProtocolV1, Status: "ok", Observation: s.Snapshot(), UpdaterVersion: buildinfo.Version}
		result, err := s.Check(ctx)
		response.Version, response.Updated = result.Version, result.Updated
		stateErr := s.populateControlState(&response)
		return response, errors.Join(err, stateErr)
	case "download", "install":
		s.controlMu.Lock()
		defer s.controlMu.Unlock()
		response := ControlResponse{Schema: ControlProtocolV1, Status: "ok", Observation: s.Snapshot(), UpdaterVersion: buildinfo.Version}
		var err error
		if request.Operation == "download" {
			var candidate workerupdate.PreparedCandidate
			candidate, err = s.Download(ctx)
			if candidate.ID != "" {
				response.Candidate = &candidate
				response.Version = candidate.Version
			}
		} else {
			var result workerupdate.Result
			result, err = s.Install(ctx, request.ApprovalID, request.Force)
			response.Version, response.Updated = result.Version, result.Updated
		}
		stateErr := s.populateControlState(&response)
		return response, errors.Join(err, stateErr)
	default:
		return ControlResponse{}, ErrInvalidControl
	}
}

// startSessionOwner runs the session-owner-start operation: it starts one generation of the enrolled account's
// session owner through the coordinator the caller resolves.
func startSessionOwner(ctx context.Context, mu sync.Locker, owners func(context.Context) (sessionowner.Coordinator, error), generation string) (ControlResponse, error) {
	mu.Lock()
	defer mu.Unlock()
	if owners == nil {
		return ControlResponse{}, ErrUnavailable
	}
	coordinator, err := owners(ctx)
	if err != nil {
		return ControlResponse{}, err
	}
	if err := coordinator.Ensure(ctx, generation); err != nil {
		return ControlResponse{}, err
	}
	return ControlResponse{Schema: ControlProtocolV1, Status: "ok"}, nil
}

// ServeSessionOwnerStart answers only session-owner-start on the control socket until ctx ends. A host with no
// updater process (a container) calls it so hostd's start request is served by the same code the updater runs.
func ServeSessionOwnerStart(ctx context.Context, socketPath string, uid, gid int, owners func(context.Context) (sessionowner.Coordinator, error)) error {
	var mu sync.Mutex
	server := controlServer{socketPath: socketPath, uid: uid, gid: gid, invokeRequest: func(ctx context.Context, request ControlRequest) (ControlResponse, error) {
		if request.Operation != "session-owner-start" {
			return ControlResponse{}, ErrUnavailable
		}
		return startSessionOwner(ctx, &mu, owners, request.Generation)
	}}
	listener, err := server.listen()
	if err != nil {
		return err
	}
	go server.serve(ctx, listener)
	return nil
}

// All control operations report the durable activation outcome. A missing
// handoff means complete only when both state records were read successfully.
func (s *Service) populateControlState(response *ControlResponse) error {
	if err := populateMachineSettings(response, s.config.StateRoot, s.config.AutomaticUpdates); err != nil {
		return err
	}
	if s.config.Active.LocalSource != nil && s.config.Active.LocalSource.Distribution == installsource.Custom {
		response.Settings.Enabled = false
		response.NextMaintenanceAt = time.Time{}
	}
	state, err := s.currentManager().TransactionState()
	if err != nil {
		return ErrRecoveryState
	}
	response.Transaction = state
	if s.config.LoadInstalledSource != nil {
		source, sourceErr := s.config.LoadInstalledSource()
		if sourceErr != nil {
			if errors.Is(sourceErr, ErrInstallationPending) {
				response.Pending = true
				response.Version = ""
				response.Transaction.ActiveVersion = ""
				response.Transaction.ActiveDigest = ""
				response.Transaction.ActiveLength = 0
				s.markActivating(response)
				return nil
			}
			return sourceErr
		}
		response.Transaction.ActiveVersion, response.Transaction.ActiveDigest, response.Transaction.ActiveLength = source.Version, source.SHA256, source.Length
		response.Transaction.ActiveSource = &source
	}
	response.ActivationFailure = string(state.Failure)
	if response.ActivationFailure != "" {
		response.ActivationOutput = candidateoutput.Read(s.config.StateRoot)
	}
	var handoff *unixActivationHandoff
	if s.config.StateRoot != "" {
		var err error
		if handoff, err = readUnixHandoff(s.config.StateRoot); err != nil {
			return ErrRecoveryState
		}
		response.Pending = handoff != nil
		// A deferred activation waiting for open terminals is not finishing: `pb update --approve --force` overrides it.
		response.Activating = handoff != nil && !handoff.ActiveTerminalBusy
	}
	if state.Stage == updateflow.StageAwaitingApproval {
		candidate, candidateErr := s.currentManager().PreparedCandidate()
		// The approved activation moved this exact candidate's staged payload into place; its readiness probe
		// reads this status, so that must not fail it (the test host rolled back .1→.2 on 170 candidate_changed probes).
		// Any other verification failure, or a handoff for another candidate, still fails status.
		consumedByActivation := handoff != nil && handoff.Candidate == state.CandidateVersion && errors.Is(candidateErr, workerupdate.ErrStagedPayloadConsumed)
		// A candidate that no longer verifies is never offered for approval (the approval re-verifies it) and must not make
		// status and check fail: the user could not even see that a newer update exists (F14-09: both failed with
		// updater_candidate_changed until the next download). A replaced, consumed or removed payload is benign and silent;
		// an unsafe file, another target or a signature that did not verify is reported, with what to run.
		if candidateErr != nil && !consumedByActivation {
			if !errors.Is(candidateErr, workerupdate.ErrPreparedCandidate) {
				return candidateErr
			}
			if reason, benign := workerupdate.PreparedRejection(candidateErr); !benign {
				response.CandidateRejected = &CandidateRejection{Version: state.CandidateVersion, Reason: reason}
			}
		}
		// No prepared candidate (an installed update finishing) is no candidate, as in download: an empty one read as a
		// download to approve with no version and no id (smoke 11-27).
		if candidateErr == nil && candidate.ID != "" {
			response.Candidate = &candidate
		}
	}
	return nil
}

// markActivating reports an activation in progress on a status whose installation is still pending enrollment: Pending
// alone cannot tell it apart from an unpaired install, and `pb update` must refuse at once only for the activation.
func (s *Service) markActivating(response *ControlResponse) {
	if s.config.StateRoot == "" {
		return
	}
	if handoff, _ := readUnixHandoff(s.config.StateRoot); handoff != nil && !handoff.ActiveTerminalBusy {
		response.Activating = true
		if response.Transaction.CandidateVersion == "" {
			response.Transaction.CandidateVersion = handoff.Candidate
		}
	}
}
