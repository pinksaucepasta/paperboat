//go:build windows

package updated

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/candidateoutput"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Microsoft/go-winio"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/releaseeligibility"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updateflow"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workerupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/selfupdate"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"golang.org/x/sys/windows"
)

var windowsActivationHandoffDelay = 2 * time.Second
var startWindowsActivator = startWindowsActivatorService

// resumeWindowsActivationForController is a seam for the controller's
// recovery path. Keeping the startup and live-controller paths on the same
// implementation is important: both paths must perform the SCM owner check
// before handing the journal back to the one-shot activator.
var resumeWindowsActivationForController = resumeWindowsActivation
var loadWindowsActivationJournalForController = loadWindowsActivationJournal

// The controller reads the installed per-user runtime on every request; these are its seams for that machine state.
var (
	windowsFeatureSourceForController           = WindowsFeatureSource
	loadWindowsRuntimeConfigForController       = hostinstall.LoadWindowsRuntimeConfigForInstance
	verifyWindowsPreparedCandidateForController = verifyWindowsPreparedCandidate
)

type windowsController struct {
	activeVersion string
	ownerSID      string
	socketPath    string
	resolve       workerupdate.Resolver
	scheduler     *autoupdate.Scheduler
	mu            controlMutex
	checkMu       sync.Mutex
	activationMu  sync.Mutex
	config        WindowsConfig
	source        workerupdate.TUFSource
	handoff       chan struct{}
	handoffOnce   sync.Once
}

func newWindowsController(config WindowsConfig) (*windowsController, error) {
	resolve := config.ResolveRelease
	var source workerupdate.TUFSource
	if resolve == nil {
		var err error
		source, err = newWindowsTUFSource(config)
		if err != nil {
			return nil, err
		}
		resolve = source.Resolve
	}
	controller := &windowsController{
		activeVersion: config.ActiveVersion,
		ownerSID:      config.OwnerSID,
		socketPath:    config.ControlSocket,
		resolve:       resolve,
		config:        config,
		source:        source,
		handoff:       make(chan struct{}),
	}
	scheduler, err := autoupdate.New(autoupdate.Config{Check: controller.automaticCheck,
		NextCheck: func(now, next time.Time) time.Time {
			return nextMachineUpdateCheck(config.StateRoot, config.AutomaticChecks, now, next)
		},
	})
	if err != nil {
		return nil, err
	}
	controller.scheduler = scheduler
	return controller, nil
}

func newWindowsTUFSource(config WindowsConfig) (workerupdate.TUFSource, error) {
	client, err := installedHostdClient(config, 31*time.Minute)
	if err != nil {
		return workerupdate.TUFSource{}, err
	}
	deferral, err := releaseeligibility.NewFileStore(filepath.Join(config.StateRoot, "deferral.json"))
	if err != nil {
		return workerupdate.TUFSource{}, err
	}
	return workerupdate.TUFSource{RepositoryURL: config.RepositoryURL, StateRoot: filepath.Join(config.StateRoot, "tuf"), MachineID: config.MachineID, FailureDomain: workerupdate.HostdFailureDomainSource{Client: client, MachineID: config.MachineID, OwnerStopped: func() bool { return windowsOwnerStopped(config) }}, Deferral: deferral}, nil
}

func (c *windowsController) tufSource() (workerupdate.TUFSource, error) {
	if c == nil {
		return workerupdate.TUFSource{}, ErrWindowsActivationUnavailable
	}
	if c.source.RepositoryURL != "" {
		return c.source, nil
	}
	return newWindowsTUFSource(c.config)
}

func (c *windowsController) run(ctx context.Context, ready func() error) error {
	if c == nil || c.scheduler == nil || !validPipePath(c.socketPath) {
		return ErrInvalidWindowsConfig
	}
	listener, err := winio.ListenPipe(c.socketPath, &winio.PipeConfig{
		SecurityDescriptor: "D:P(A;;GRGW;;;SY)(A;;GRGW;;;" + c.ownerSID + ")",
		InputBufferSize:    16 << 10,
		OutputBufferSize:   16 << 10,
	})
	if err != nil {
		return err
	}
	defer listener.Close()
	stopSessionOwnerReconcile := startSessionOwnerReconcile(ctx, c.config.SessionOwners, c.config.ReconcileCarrier, &c.mu)
	defer stopSessionOwnerReconcile()
	go func() {
		select {
		case <-ctx.Done():
		case <-c.handoff:
		}
		_ = listener.Close()
	}()
	go func() { defer safego.Report(); _ = c.scheduler.Run(ctx) }()
	if ready != nil {
		if err := ready(); err != nil {
			return err
		}
	}
	for {
		connection, acceptErr := listener.Accept()
		if acceptErr != nil {
			if ctx.Err() != nil || activationRequested(c.handoff) || errors.Is(acceptErr, net.ErrClosed) {
				return nil
			}
			return acceptErr
		}
		activationPending, _ := c.handle(connection)
		_ = connection.Close()
		if activationPending {
			if err := c.handoffActivation(ctx, func(context.Context) error {
				err := startWindowsActivator(c.config.OwnerSID)
				if errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
					return nil
				}
				return err
			}); err != nil {
				continue
			}
			return nil
		}
	}
}

// Launch must acknowledge SCM ownership before the updater relinquishes its
// control pipe. Failed launches keep the controller available for retry.
func (c *windowsController) handoffActivation(ctx context.Context, launch func(context.Context) error) error {
	c.activationMu.Lock()
	defer c.activationMu.Unlock()
	if activationRequested(c.handoff) {
		return nil
	}
	bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if delay := windowsActivationHandoffDelay; delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-bounded.Done():
			return bounded.Err()
		case <-timer.C:
		}
	}
	if err := bounded.Err(); err != nil {
		return err
	}
	if err := launch(bounded); err != nil {
		return err
	}
	c.handoffOnce.Do(func() { close(c.handoff) })
	return nil
}

func (c *windowsController) handle(connection net.Conn) (bool, error) {
	return handleWindowsControl(context.Background(), connection, c.invoke)
}

func handleWindowsControl(ctx context.Context, connection net.Conn, invoke func(context.Context, ControlRequest) (ControlResponse, error)) (bool, error) {
	if connection == nil {
		return false, ErrInvalidControl
	}
	readDeadline := time.Now().Add(controlRequestReadTimeout)
	if requestDeadline, ok := ctx.Deadline(); ok && requestDeadline.Before(readDeadline) {
		readDeadline = requestDeadline
	}
	_ = connection.SetDeadline(readDeadline)
	reader := bufio.NewReaderSize(io.LimitReader(connection, (4<<10)+1), (4<<10)+1)
	body, err := reader.ReadBytes('\n')
	if err != nil || len(body) == 0 || len(body) > 4<<10 {
		return false, json.NewEncoder(connection).Encode(ControlResponse{Schema: ControlProtocolV1, Status: "error", ErrorCode: "invalid_request"})
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var request ControlRequest
	var extra any
	if decoder.Decode(&request) != nil || decoder.Decode(&extra) != io.EOF || request.Schema != ControlProtocolV1 || !validControlRequest(request) {
		return false, json.NewEncoder(connection).Encode(ControlResponse{Schema: ControlProtocolV1, Status: "error", ErrorCode: "invalid_request"})
	}
	ctx, cancel := context.WithTimeout(ctx, controlOperationTimeout(request.Operation))
	defer cancel()
	if deadline, ok := ctx.Deadline(); ok {
		_ = connection.SetDeadline(deadline)
	}
	response, invokeErr := invoke(ctx, request)
	if invokeErr != nil {
		response.Schema = ControlProtocolV1
		response.Status = "error"
		response.ErrorCode = controlErrorCodeWindows(invokeErr)
		response.ErrorMessage = boundedControlErrorMessage(invokeErr)
	}
	if response.Schema == "" {
		response.Schema = ControlProtocolV1
	}
	if response.Status == "" {
		response.Status = "ok"
	}
	if err := json.NewEncoder(connection).Encode(response); err != nil {
		return false, err
	}
	return request.Operation == "install" && response.Pending && invokeErr == nil, nil
}

func (c *windowsController) observeSignedRelease(ctx context.Context, response ControlResponse) (ControlResponse, error) {
	c.checkMu.Lock()
	result, err := c.scheduler.ObserveCheck(ctx, func(ctx context.Context) (autoupdate.Result, error) {
		workerResult, resolveErr := resolveRelease(ctx, c.activeVersion, c.resolve)
		return autoupdate.Result{Version: workerResult.Version}, resolveErr
	})
	c.checkMu.Unlock()
	response.Version, response.Updated, response.Observation = result.Version, false, c.scheduler.Snapshot()
	return response, err
}

func (c *windowsController) invoke(ctx context.Context, request ControlRequest) (ControlResponse, error) {
	return c.invokeWithAutomatic(ctx, request, false)
}

func (c *windowsController) invokeWithAutomatic(ctx context.Context, request ControlRequest, automatic bool) (ControlResponse, error) {
	if request.Operation == "session-owner-start" {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.config.SessionOwners == nil {
			return ControlResponse{}, ErrUnavailable
		}
		coordinator, err := c.config.SessionOwners(ctx)
		if err != nil {
			return ControlResponse{}, err
		}
		if err := coordinator.Ensure(ctx, request.Generation); err != nil {
			return ControlResponse{}, err
		}
		return ControlResponse{Schema: ControlProtocolV1, Status: "ok"}, nil
	}
	if c.config.Source.Distribution == installsource.Custom && (request.Operation == "check" || request.Operation == "download" || request.Operation == "install" || request.Operation == "settings" && request.Settings != nil && request.Settings.Enabled) {
		return ControlResponse{}, ErrCustomInstallation
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	committedSource, err := windowsFeatureSourceForController(ctx, c.config)
	currentVersion := committedSource.Version
	if err != nil {
		return ControlResponse{}, err
	}
	c.activeVersion = currentVersion
	instance, err := service.WindowsUserInstance(c.config.OwnerSID)
	if err != nil {
		return ControlResponse{}, err
	}
	installed, err := loadWindowsRuntimeConfigForController(instance)
	if err != nil {
		return ControlResponse{}, err
	}
	c.config.ActiveVersion = currentVersion
	response := ControlResponse{Schema: ControlProtocolV1, Status: "ok", Version: c.activeVersion, Observation: c.scheduler.Snapshot(), Pending: !installed.Committed}
	if !installed.Committed {
		switch request.Operation {
		case "check":
			// Reading signed release metadata does not touch the uncommitted installation (see checkWhileEnrollmentPending).
			return c.observeSignedRelease(ctx, response)
		case "download", "install":
			if !automatic {
				// Not a silent success: `pb update` installs the signed bundle through the supplied-install path instead.
				return response, ErrInstallationPending
			}
			return response, nil
		case "settings":
			if request.Settings != nil {
				return response, nil
			}
		}
	}
	if request.Operation == "settings" {
		previous, previousErr := machineUpdateSettings(c.config.StateRoot, c.config.AutomaticChecks, nil)
		settings, err := machineUpdateSettings(c.config.StateRoot, c.config.AutomaticChecks, request.Settings)
		if err != nil {
			return response, err
		}
		if c.config.Source.Distribution == installsource.Custom {
			settings.Enabled = false
		}
		response.Settings = &settings
		if settings.Enabled {
			response.NextMaintenanceAt = settings.NextMaintenance(time.Now())
		}
		if request.Settings != nil {
			anchorMaintenanceWindow(c.config.StateRoot, previous, previousErr == nil, settings, c.config.Source.SHA256, time.Now())
			c.scheduler.Wake()
		}
		return response, nil
	}
	if err := populateMachineSettings(&response, c.config.StateRoot, c.config.AutomaticChecks); err != nil {
		return response, err
	}
	if c.config.Source.Distribution == installsource.Custom {
		response.Settings.Enabled = false
		response.NextMaintenanceAt = time.Time{}
	}
	// Settings can change after the scheduler's initial read or its download.
	// Recheck under the same lock as activation before accepting an automatic
	// install, so opting out cannot race the scheduler into a cutover.
	if automatic && response.Settings != nil && !response.Settings.Enabled {
		return response, nil
	}
	blocked, blockErr := c.activationBlockedReadOnlyContext(ctx)
	if blockErr != nil {
		return response, blockErr
	}
	// A staged candidate that nobody approved yet holds the journal for no activator, so checking and downloading
	// stay open: the scheduler's check is download-then-install, and the fence made every automatic check after
	// the first staged candidate die with check_failed (slot 6, .7 to .8, 2026-11-11: the machine never updated
	// itself; a manual 'update download' failed the same way).
	if blocked && (request.Operation == "download" || request.Operation == "check") {
		journal, err := loadWindowsActivationJournalForController(c.config)
		if err != nil {
			return response, err
		}
		if windowsAwaitsFirstApproval(journal) {
			blocked = false
		}
	}
	if blocked && request.Operation == "install" {
		journal, err := loadWindowsActivationJournalForController(c.config)
		if err != nil {
			return response, err
		}
		// The first approval of a staged candidate reaches the install path below, which records it; the
		// fence there would otherwise reject every request while the candidate waits (Windows test machine 2026-11-10).
		if windowsFirstApproval(journal, request.ApprovalID) {
			blocked = false
		} else {
			if request.ApprovalID != journal.Candidate.ID || journal.ApprovedCandidateID != request.ApprovalID {
				return response, workerupdate.ErrApprovalRequired
			}
			// The activator can already hold this journal in memory. Without its
			// cross-process ownership, this controller cannot change its grant.
			if request.Force && !automatic && !journal.Force {
				return response, ErrWindowsActivationUnavailable
			}
			blocked, blockErr = c.activationBlockedContext(ctx)
			if blockErr != nil {
				return response, blockErr
			}
			if blocked {
				// Recovery has acknowledged the existing activator. Return the
				// pending handoff to run so this controller also releases its pipe.
				response.Pending = true
				response.Activating = true
				response.Transaction = windowsTransactionState(journal)
				response.Transaction.ActiveVersion = response.Version
				response.Transaction.ActiveDigest = committedSource.SHA256
				response.Transaction.ActiveLength = committedSource.Length
				candidate := journal.Candidate
				response.Candidate = &candidate
				return response, nil
			}
		}
	}
	if blocked && request.Operation != "status" {
		return response, ErrWindowsActivationUnavailable
	}
	switch request.Operation {
	case "status":
		if journal, err := loadWindowsActivationJournalForController(c.config); err == nil {
			response.Transaction = windowsTransactionState(journal)
			response.Transaction.ActiveVersion = response.Version
			response.Transaction.ActiveDigest = committedSource.SHA256
			response.Transaction.ActiveLength = committedSource.Length
			if journal.Stage != windowsActivationCommitted && journal.Stage != windowsActivationRolledBack {
				if err := verifyWindowsPreparedCandidateForController(ctx, journal); err != nil {
					return response, err
				}
				candidate := journal.Candidate
				response.Candidate = &candidate
			}

			response.Pending = journal.Stage != windowsActivationAwaitingApproval && journal.Stage != windowsActivationCommitted && journal.Stage != windowsActivationRolledBack
			response.Activating = response.Pending
			response.Updated = journal.Version == c.activeVersion && journal.Stage == windowsActivationCommitted
			if journal.PreviousVersion == c.activeVersion {
				switch journal.Stage {
				case windowsActivationRolledBack:
					response.ActivationFailure = "activation_failed"
				case windowsActivationRollingBack, windowsActivationRollbackReady:
					response.ActivationFailure = "recovery_pending"
				}
			}
		}
		if response.ActivationFailure == "" || response.ActivationFailure == "activation_failed" {
			reportWindowsRolledBackUpdate(c.config.StateRoot, c.activeVersion, &response)
		}
		if response.ActivationFailure != "" {
			response.ActivationOutput = candidateoutput.Read(c.config.StateRoot)
		}
		return response, nil
	case "check":
		// A manual check is read-only. Calling Scheduler.CheckNow here used the
		// automatic activation callback and could stage, stop services, and roll
		// back a release merely because the user asked what version was current.
		return c.observeSignedRelease(ctx, response)
	case "download", "install":
		if c.config.RepositoryURL == "" {
			return response, ErrWindowsActivationUnavailable
		}
		c.checkMu.Lock()
		defer c.checkMu.Unlock()
		source, err := c.tufSource()
		if err != nil {
			return response, err
		}
		resolve := source.ResolveManual
		if automatic {
			resolve = source.Resolve
		}
		release, found, err := resolve(ctx)
		if err != nil {
			return response, err
		}
		if !found {
			if automatic {
				return response, nil
			}
			return response, workerupdate.ErrPreparedCandidate
		}
		comparison, err := compareWindowsInstalledVersion(release.Version, c.activeVersion, c.config.Source)
		if err != nil || comparison < 0 {
			return response, workerupdate.ErrInvalidRelease
		}
		if comparison == 0 {
			return response, nil
		}
		candidate, err := workerupdate.PreparedCandidateForRelease(release)
		if err != nil {
			return response, err
		}
		if request.Operation == "download" {
			journal, stageErr := stageWindowsActivation(ctx, c.config, release, !automatic)
			if stageErr != nil {
				return response, stageErr
			}
			response.Candidate = &candidate
			response.Transaction = windowsTransactionState(journal)
			response.Transaction.ActiveVersion = response.Version
			response.Transaction.ActiveDigest = committedSource.SHA256
			response.Transaction.ActiveLength = committedSource.Length
			return response, nil
		}
		journal, err := loadWindowsActivationJournal(c.config)
		if err != nil {
			return response, errors.Join(workerupdate.ErrPreparedCandidate, err)
		}
		if journal.Stage != windowsActivationAwaitingApproval {
			return response, ErrApprovalRequired
		}
		if request.ApprovalID != candidate.ID || journal.Candidate.ID != candidate.ID {
			return response, ErrCandidateChanged
		}
		if err = verifyWindowsPreparedCandidate(ctx, journal); err != nil {
			return response, err
		}
		backend := newWindowsSCMActivationBackend(c.config)
		if release.SupervisorMaintenance {
			owner, ownerErr := backend.ownerControlClient()
			if ownerErr != nil {
				return response, ownerErr
			}
			if err := planOwnerMaintenance(ctx, c.config.StateRoot, owner, release, request.Force); err != nil {
				return response, err
			}
		}
		if err = backend.AuthorizeRecovery(ctx, journal); err != nil {
			return response, err
		}
		if automatic {
			if err = c.refuseWhileConnectionsAreOpen(ctx, release.Version); err != nil {
				return response, err
			}
		}
		journal.ApprovedCandidateID = candidate.ID
		journal.ManualApproval = !automatic
		journal.Force = !automatic && request.Force
		journal.StartedAt = time.Now().UTC()
		if err = backend.WriteJournal(journal); err != nil {
			return response, err
		}
		helper, helperErr := windowsPreparedHelper(c.config, journal)
		if helperErr != nil {
			return response, helperErr
		}
		if err = installWindowsActivatorService(helper, c.config.OwnerSID); err != nil {
			return response, err
		}
		journal.Stage = windowsActivationStaged
		if err = backend.WriteJournal(journal); err != nil {
			return response, err
		}
		response.Candidate = &candidate
		response.Version = release.Version
		response.Pending = true
		response.Transaction = windowsTransactionState(journal)
		response.Transaction.ActiveVersion = response.Version
		response.Transaction.ActiveDigest = committedSource.SHA256
		response.Transaction.ActiveLength = committedSource.Length
		return response, nil
	default:
		return ControlResponse{}, ErrInvalidControl
	}
}

func windowsTransactionState(journal windowsActivationJournal) workerupdate.TransactionState {
	state := workerupdate.TransactionState{
		Schema: workerupdate.TransactionSchemaV1, TransactionID: journal.TransactionID,
		ActiveVersion: journal.PreviousVersion, CandidateVersion: journal.Version,
		UpdatedAt: journal.StartedAt, HealthDeadline: journal.HealthDeadline,
	}
	switch journal.Stage {
	case windowsActivationAwaitingApproval:
		state.Stage = updateflow.StageAwaitingApproval
	case windowsActivationStaged:
		state.Stage = updateflow.StageStaged
	case windowsActivationSwitching:
		state.Stage = updateflow.StageCutover
	case windowsActivationServicesLive, windowsActivationCommitReady:
		state.Stage = updateflow.StageMonitoring
	case windowsActivationCommitted:
		state.Stage, state.ActiveVersion = updateflow.StageCommitted, journal.Version
	case windowsActivationRollingBack, windowsActivationRollbackReady:
		state.Stage = updateflow.StageRollback
	case windowsActivationRolledBack:
		state.Stage, state.Quarantined = updateflow.StageIdle, true
	}
	if journal.Failure != "" {
		state.Failure = updateflow.FailureHealth
	}
	return state
}

func activationRequested(channel <-chan struct{}) bool {
	select {
	case <-channel:
		return true
	default:
		return false
	}
}

func (c *windowsController) checkRelease(ctx context.Context) (autoupdate.Result, error) {
	// As automaticCheck on unix: no release lookup while an activation holds hostd's stability gate (ded7a1c00).
	if journal, err := loadWindowsActivationJournalForController(c.config); err == nil && windowsActivationBlocksVersion(journal, c.activeVersion) && !windowsAwaitsFirstApproval(journal) {
		return autoupdate.Result{Version: c.activeVersion}, nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return autoupdate.Result{}, err
	}
	c.checkMu.Lock()
	defer c.checkMu.Unlock()
	result, err := resolveRelease(ctx, c.activeVersion, c.resolve)
	return autoupdate.Result{Version: result.Version}, err
}

func (c *windowsController) activationBlocked() (bool, error) {
	return c.activationBlockedContext(context.Background())
}

// activationBlockedReadOnlyContext reports whether the active version is
// fenced by a nonterminal transaction without attempting to hand the journal
// back to the one-shot activator. Status and check requests use this path so
// diagnostics cannot mutate SCM, binaries, or the journal.
func (c *windowsController) activationBlockedReadOnlyContext(_ context.Context) (bool, error) {
	if c == nil {
		return true, ErrWindowsActivationUnavailable
	}
	journal, err := loadWindowsActivationJournalForController(c.config)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	return windowsActivationBlocksVersion(journal, c.activeVersion), nil
}

// activationBlockedContext also repairs a live updater that started while an
// activator owned a transaction. Startup can observe that owner and continue,
// but the owner may then exit before publishing a terminal journal (for
// example after a failed rollback verification). In that case no later
// service start occurs, so the controller must reclaim any nonterminal journal
// that the activator can safely resume.
//
// The recovery helper repeats the SCM owner check immediately before creating
// or starting the activator service. activationMu only serializes requests in
// this controller; the SCM check remains the cross-process ownership guard.
func (c *windowsController) activationBlockedContext(ctx context.Context) (bool, error) {
	if c == nil {
		return true, ErrWindowsActivationUnavailable
	}
	if ctx == nil {
		return true, ErrWindowsActivationUnavailable
	}
	c.activationMu.Lock()
	defer c.activationMu.Unlock()

	journal, err := loadWindowsActivationJournalForController(c.config)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	if !windowsActivationBlocksVersion(journal, c.activeVersion) {
		return false, nil
	}
	if windowsActivationNeedsControllerRecovery(journal, c.activeVersion) {
		if _, resumeErr := resumeWindowsActivationForController(ctx, c.config); resumeErr != nil {
			// A stale transaction must remain fenced if SCM recovery is
			// temporarily unavailable. Preserve the typed control error so
			// clients can retry instead of treating this as an unrelated check
			// failure.
			return true, errors.Join(ErrWindowsActivationUnavailable, resumeErr)
		}
		// The activator owns the transaction asynchronously. Re-read the
		// journal so a very fast rollback completion unblocks this request,
		// while a still-running recovery remains fenced.
		journal, err = loadWindowsActivationJournalForController(c.config)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return true, err
		}
	}
	return windowsActivationBlocksVersion(journal, c.activeVersion), nil
}

func controlErrorCodeWindows(err error) string {
	if errors.Is(err, ErrInstallationPending) {
		return "installation_pending"
	}
	if errors.Is(err, ErrCustomInstallation) {
		return "custom_installation"
	}
	if errors.Is(err, workerupdate.ErrApprovalRequired) || errors.Is(err, ErrApprovalRequired) {
		return "approval_required"
	}
	if errors.Is(err, workerupdate.ErrPreparedCandidate) || errors.Is(err, ErrCandidateChanged) {
		return "candidate_changed"
	}
	var busy *autoupdate.ActiveTerminalSessionsError
	if errors.As(err, &busy) {
		return autoupdate.BlockedActiveTerminalSessions
	}
	if errors.Is(err, workerupdate.ErrQuarantined) {
		return "release_quarantined"
	}
	if errors.Is(err, ErrWindowsActivationUnavailable) {
		return "activation_unavailable"
	}
	if errors.Is(err, ErrUnavailable) {
		return "activation_unavailable"
	}
	return "check_failed"
}

func compareWindowsInstalledVersion(candidate, active string, source installsource.Source) (int, error) {
	if source.Validate() == nil && source.Version == active && source.Distribution == installsource.Custom {
		return 1, nil
	}
	return selfupdate.CompareVersions(candidate, active)
}

// windowsFirstApproval reports whether the request approves, for the first time, the candidate waiting in the
// journal: nothing has been approved yet, so no activator can hold the journal.
func windowsFirstApproval(journal windowsActivationJournal, approvalID string) bool {
	return windowsAwaitsFirstApproval(journal) && approvalID != "" && approvalID == journal.Candidate.ID
}

// windowsAwaitsFirstApproval reports a staged candidate nobody approved: no activator can hold its journal.
func windowsAwaitsFirstApproval(journal windowsActivationJournal) bool {
	return journal.Stage == windowsActivationAwaitingApproval && journal.ApprovedCandidateID == ""
}
