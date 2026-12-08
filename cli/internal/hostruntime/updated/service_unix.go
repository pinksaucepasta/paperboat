//go:build darwin || linux

// Package updated discovers updates, prepares verified artifacts for review, and
// installs only an exactly approved candidate, with native restart and recovery.
package updated

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/releaseeligibility"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updateflow"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workerupdate"
)

var ErrInvalidConfig = errors.New("invalid paperboat-updated configuration")

// activationFailure retains the original error identity while exposing only a
// finite local diagnostic reason. Error text never formats the wrapped cause.
type activationFailure struct {
	phase, reason string
	// state is the daemon state a readiness probe saw (daemon_state only), for the failure log.
	state string
	cause error
}

func (e *activationFailure) Error() string { return "update " + e.phase + " failed: " + e.reason }
func (e *activationFailure) Unwrap() error { return e.cause }

// FailureStep and FailureReason let the update journal record where a rolled-back update failed.
func (e *activationFailure) FailureStep() string   { return e.phase }
func (e *activationFailure) FailureReason() string { return e.reason }

func healthFailure(reason string, cause error) error {
	return &activationFailure{phase: "health", reason: reason, cause: cause}
}

type Config struct {
	ApplyPrepared    func(context.Context, workerupdate.PreparedActivation) (installsource.Source, error)
	FinalizePrepared func(context.Context, installsource.Source) error
	// RecoverPrepared runs the native recovery of an interrupted installation and returns the
	// source it committed (the candidate's, or the restored previous one).
	RecoverPrepared     func(context.Context) (installsource.Source, error)
	RecoveryExecutable  string
	LoadInstalledSource func() (installsource.Source, error)
	// NativeRecoveryStarted proves an exact protected native receipt or committed
	// source. Candidate is the staged executable payload, not a macOS package.
	NativeRecoveryStarted func(context.Context, workerupdate.Release, workerupdate.Release) (bool, error)
	AutomaticUpdates      bool
	StateRoot             string
	Binary                string
	BinaryRollback        string
	BinaryStaged          string
	Active                workerupdate.Release
	WorkerUID             int
	WorkerGID             int
	SocketPath            string
	Token                 []byte
	// OwnerStoppedFile is hostd's owner-stopped flag (hostdproto.OwnerStoppedFile); empty means never stopped.
	OwnerStoppedFile     string
	RepositoryURL        string
	MachineID            string
	Health               workerupdate.HealthChecker
	ActivationGate       workerupdate.ActivationGate
	Events               workerupdate.EventSink
	ActivationController UnixActivationController
	Participants         UnixParticipants
	Environment          map[string]string
	// RefreshManuals runs the committed executable's bundled-manual extractor.
	// Failure is a warning only; it never fails the committed update.
	PriorOwnerRecorded func(context.Context, workerupdate.Release) (bool, error)
	RefreshManuals     func(context.Context) error
	// SessionOwners resolves the protected installed account metadata for owner
	// recovery and retirement. Control requests provide only a generation ID.
	ReconcileCarrier func(context.Context) error
	SessionOwners    func(context.Context) (sessionowner.Coordinator, error)
	// ControlSocket is the fixed local socket exposed to the enrolled user for
	// pb update, check, and status. It is not an updater command channel.
	ControlSocket string
}

type Service struct {
	manager *workerupdate.Manager
	source  workerupdate.TUFSource
	// authorize is signed policy for a version already on this machine (source.AuthorizeRecovery).
	authorize     func(ctx context.Context, version, platform, architecture string) error
	scheduler     *autoupdate.Scheduler
	control       controlServer
	controlMu     controlMutex
	managerMu     sync.RWMutex
	config        Config
	managerConfig workerupdate.Config
}

func New(config Config) (*Service, error) {
	if !filepath.IsAbs(config.StateRoot) || !filepath.IsAbs(config.ControlSocket) || !validUnixWorkerIdentity(config.WorkerUID, config.WorkerGID) || len(config.Token) != 32 || config.SocketPath == "" || config.RepositoryURL == "" && (config.Active.LocalSource == nil || config.Active.LocalSource.Distribution != installsource.Custom) || config.MachineID == "" || config.Health == nil || config.ActivationController == nil || config.Participants == nil {
		return nil, ErrInvalidConfig
	}
	if config.ApplyPrepared == nil || config.RecoverPrepared == nil || config.LoadInstalledSource == nil {
		return nil, ErrInvalidConfig
	}
	if err := secureRoot(config.StateRoot); err != nil {
		return nil, err
	}
	tufRoot, err := secureChild(config.StateRoot, "tuf")
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"index", "targets"} {
		if _, err := secureChild(tufRoot, name); err != nil {
			return nil, err
		}
	}
	client, err := hostdproto.NewClient(config.SocketPath, config.Token, 35*time.Second, "")
	if err != nil {
		return nil, err
	}
	if config.ActivationGate == nil {
		// Stability checks can span the signed policy's full 30-minute window.
		// The request context bounds the check; short control RPC deadlines must
		// not truncate it and roll back an otherwise healthy installation.
		gateClient, clientErr := hostdproto.NewClient(config.SocketPath, config.Token, 31*time.Minute, "")
		if clientErr != nil {
			return nil, clientErr
		}
		config.ActivationGate, err = workerupdate.NewDeploymentActivationGate(workerupdate.DeploymentActivationGateConfig{Provider: workerupdate.HostdDeploymentProvider{Client: gateClient}})
		if err != nil {
			return nil, err
		}
	}
	deferral, err := releaseeligibility.NewFileStore(filepath.Join(config.StateRoot, "deferral.json"))
	if err != nil {
		return nil, err
	}
	ownerStopped := func() bool {
		return config.OwnerStoppedFile != "" && hostdproto.OwnerStoppedAt(config.OwnerStoppedFile)
	}
	source := workerupdate.TUFSource{RepositoryURL: config.RepositoryURL, StateRoot: filepath.Join(config.StateRoot, "tuf"), MachineID: config.MachineID, FailureDomain: workerupdate.HostdFailureDomainSource{Client: client, MachineID: config.MachineID, OwnerStopped: ownerStopped}, Deferral: deferral}
	service := &Service{source: source, config: config, managerConfig: workerupdate.Config{OwnerStopped: ownerStopped, StatePath: filepath.Join(config.StateRoot, "transaction.json"), Binary: config.Binary, BinaryStaged: config.BinaryStaged, Active: config.Active, OwnerUID: 0, OwnerGID: 0, Fetcher: source, Hostd: client, Health: config.Health, Gate: config.ActivationGate, Events: config.Events, MonitorWindow: 10 * time.Minute, HealthInterval: time.Second}}
	service.authorize = source.AuthorizeRecovery
	service.managerConfig.ApplyPrepared = service.applyPrepared
	service.managerConfig.RecoverPrepared = service.recoverPrepared
	service.managerConfig.RecoveryExecutable = config.RecoveryExecutable
	service.managerConfig.FinalizePrepared = service.finalizePrepared
	manager, err := service.newManager(config.Active)
	if err != nil {
		return nil, err
	}
	service.manager = manager
	scheduler, err := autoupdate.New(autoupdate.Config{Check: service.automaticCheck,
		NextCheck: func(now, next time.Time) time.Time {
			return nextMachineUpdateCheck(config.StateRoot, config.AutomaticUpdates, now, next)
		},
	})
	if err != nil {
		return nil, err
	}
	if err = seedUnixBlockedUpdate(config.StateRoot, scheduler); err != nil {
		return nil, err
	}
	service.scheduler = scheduler
	service.control = controlServer{socketPath: config.ControlSocket, uid: config.WorkerUID, gid: config.WorkerGID, invokeRequest: service.controlRequestWithRequest}
	return service, nil
}

func validUnixWorkerIdentity(uid, gid int) bool {
	return uid > 0 && gid > 0 || uid == 0 && gid == 0
}

func seedUnixBlockedUpdate(root string, scheduler *autoupdate.Scheduler) error {
	var requiredVersion string
	var nextCheckAt time.Time
	handoff, err := readUnixHandoff(root)
	if err != nil {
		return err
	}
	if handoff != nil && handoff.ActiveTerminalBusy {
		requiredVersion, nextCheckAt = handoff.BusyRequiredVersion, handoff.BusyNextCheckAt
	}
	journal, err := updateflow.Load(filepath.Join(root, "transaction.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && journal.BlockedReason == autoupdate.BlockedActiveTerminalSessions {
		requiredVersion, nextCheckAt = journal.RequiredVersion, journal.NextCheckAt
	}
	if requiredVersion == "" {
		return nil
	}
	return scheduler.SeedBlockedActiveTerminalSessions(requiredVersion, nextCheckAt)
}

func (s *Service) Run(ctx context.Context) error {
	return s.run(ctx, nil)
}

// abandonUnavailableCandidate ends a resumed activation whose approved payload no longer exists or was
// superseded by a newer release. A rolled-back installation consumes it, so retrying on every start would restart-loop the updater
// for good. The approval is reset to an idle journal that records the failure and the helper is
// retired; any other failure is returned unchanged.
func (s *Service) abandonUnavailableCandidate(ctx context.Context, cause error) error {
	abandoned, err := abandonCandidate(ctx, s.currentManager(), cause, s.config.LoadInstalledSource, nil)
	if err != nil {
		return errors.Join(cause, err)
	}
	if !abandoned {
		return cause
	}
	return retireUnixHandoff(ctx, s.config.StateRoot, s.config.ActivationController)
}

// recoverUnderActivationLock runs the recoveries of state a dead writer left: the native-install marker, an
// unfinished transaction, a handoff without its helper. The caller holds the activation lock, which a live
// installer, activation or helper holds for its whole run, so what it finds is a dead writer's. At start (periodic
// false) it also restarts a helper for any retained handoff; a running updater (periodic) only does so for one
// whose activation had Started, because a queued one is retried by its own schedule and restarting its helper
// every tick would be a retry storm. It reports whether it changed state: the caller's in-memory view is stale then.
func (s *Service) recoverUnderActivationLock(ctx context.Context, periodic bool) (acted bool, _ error) {
	if pending, err := nativeInstallPending(s.config.StateRoot); err != nil {
		return false, err
	} else if pending {
		// An installer holds this lock for its whole run, so a marker seen under the lock is a dead
		// installer's: restore the pre-install transaction instead of refusing activation forever.
		if err := RollbackUnixNativeInstall(s.config.StateRoot); err != nil {
			return false, fmt.Errorf("roll back the interrupted native install: %w", err)
		}
		acted = true
	}
	handoff, handoffErr := readUnixHandoff(s.config.StateRoot)
	if handoffErr != nil {
		return acted, handoffErr
	}
	if handoff == nil {
		// New already bound this manager to the verified executing release.
		// Recover owns reconciliation with an older native-install journal;
		// refreshing from that journal first would reject the new executable.
		before, _ := s.currentManager().TransactionState()
		// A missing journal (pb install deletes it under this lock) is created idle by Recover: first-run
		// setup, not a dead writer's state, so it must not restart the updater 30 s after every install.
		missing := before.TransactionID == ""
		if err := s.currentManager().Recover(ctx); err != nil {
			if periodic && errors.Is(err, workerupdate.ErrBlocked) {
				return acted, nil // a cutover record is the activation helper's to recover (its handoff), never this loop's
			}
			return acted, err
		}
		after, err := s.currentManager().TransactionState()
		return acted || err == nil && !missing && after != before, nil
	}
	if periodic && !handoff.Started && !handoff.ParticipantsTouched {
		return acted, nil // queued, or the helper has not begun: its own schedule owns it
	}
	if s.config.Active.Version != handoff.Previous.Version {
		if periodic {
			return acted, nil // this process's view of the active release is stale: the restart path decides
		}
		// A separately verified native package install is allowed to supersede an
		// older interrupted transaction. The manager validates the signed active
		// identity and atomically resets only a permitted older journal before the
		// activation owner retires its now-obsolete helper and marker.
		if err := s.currentManager().Recover(ctx); err != nil {
			return acted, err
		}
		state, err := s.currentManager().TransactionState()
		if err != nil || state.Stage != "idle" || state.ActiveVersion != s.config.Active.Version {
			return acted, errors.Join(err, workerupdate.ErrBlocked)
		}
		return true, retireUnixHandoff(ctx, s.config.StateRoot, s.config.ActivationController)
	}
	state, err := s.currentManager().TransactionState()
	if err != nil {
		return acted, err
	}
	if handoff.ActiveTerminalBusy && state.Stage == updateflow.StageIdle {
		return true, retireUnixHandoff(ctx, s.config.StateRoot, s.config.ActivationController)
	}
	if !s.config.AutomaticUpdates && !handoff.Manual && !handoff.Started {
		return true, retireUnixHandoff(ctx, s.config.StateRoot, s.config.ActivationController)
	}
	if err = s.config.ActivationController.Install(ctx, filepath.Join(s.config.StateRoot, "activation", "pb"), s.config.Environment); err != nil {
		return acted, s.abandonUnavailableCandidate(ctx, err)
	}
	return acted, nil // the helper finishes the activation; it is not state this process must re-read
}

// RecoverDeadWriters is recoverUnderActivationLock for a running updater: it tries the activation lock without
// waiting and borrows the control mutex, so a live writer (an installer, an activation, a control request) is
// never touched. It reports whether it changed state, after which the caller restarts the updater.
func (s *Service) RecoverDeadWriters(ctx context.Context) (bool, error) {
	if s == nil || s.currentManager() == nil {
		return false, ErrInvalidConfig
	}
	borrowed, ok := s.controlMu.borrow(ctx)
	if !ok {
		return false, nil
	}
	defer s.controlMu.returnBorrowed()
	lock, err := unixActivationLock(s.config.StateRoot)
	if errors.Is(err, ErrActivationPending) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	acted, err := s.recoverUnderActivationLock(borrowed, true)
	return acted, errors.Join(err, lock.Close())
}

// RunWithReady is the service-manager entry point for Unix service
// declarations using Type=notify. The callback runs only after the updater's
// authenticated control listener has been created, so READY=1 cannot race
// service initialization.
func (s *Service) RunWithReady(ctx context.Context, ready func() error) error {
	return s.run(ctx, ready)
}

func (s *Service) run(ctx context.Context, ready func() error) (resultErr error) {
	if s == nil || s.currentManager() == nil || s.scheduler == nil {
		return ErrInvalidConfig
	}
	lock, lockErr := unixActivationLock(s.config.StateRoot)
	if lockErr == nil {
		releaseLock := func() error {
			if lock == nil {
				return nil
			}
			owned := lock
			lock = nil
			return owned.Close()
		}
		defer func() { resultErr = errors.Join(resultErr, releaseLock()) }()
		if _, err := s.recoverUnderActivationLock(ctx, false); err != nil {
			return err
		}
		if err := releaseLock(); err != nil {
			return err
		}
	} else if !errors.Is(lockErr, ErrActivationPending) {
		return lockErr
	}
	listener, err := s.control.listen()
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := closeControlListener(listener); closeErr != nil {
			resultErr = errors.Join(resultErr, closeErr)
		}
		if removeErr := os.Remove(s.control.socketPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			resultErr = errors.Join(resultErr, removeErr)
		}
	}()
	go s.control.serve(ctx, listener)
	stopSessionOwnerReconcile := startSessionOwnerReconcile(ctx, s.config.SessionOwners, s.config.ReconcileCarrier, &s.controlMu)
	defer stopSessionOwnerReconcile()
	if ready != nil {
		if err := ready(); err != nil {
			return err
		}
	}
	return s.scheduler.Run(ctx)
}

// Download prepares the signed candidate without launching it or stopping services.
func (s *Service) Download(ctx context.Context) (workerupdate.PreparedCandidate, error) {
	return s.downloadWithResolver(ctx, s.source.ResolveManual, true)
}

func (s *Service) downloadWithResolver(ctx context.Context, resolve workerupdate.Resolver, manual bool) (workerupdate.PreparedCandidate, error) {
	if s == nil || s.currentManager() == nil {
		return workerupdate.PreparedCandidate{}, ErrInvalidConfig
	}
	if err := s.requireCommittedSource(); err != nil {
		return workerupdate.PreparedCandidate{}, err
	}
	if err := s.lockedNoHandoff(func() error { return s.refreshManager() }); err != nil {
		return workerupdate.PreparedCandidate{}, err
	}
	// The release lookup runs without the activation lock: offline it waits for its deadline, and holding the lock
	// meanwhile refused every local `pb update --from` as busy (S11, 2026-12-05).
	release, found, err := resolve(ctx)
	if err != nil || !found {
		return workerupdate.PreparedCandidate{}, err
	}
	lock, err := unixActivationLock(s.config.StateRoot)
	if err != nil {
		return workerupdate.PreparedCandidate{}, err
	}
	defer lock.Close()
	if handoff, err := readUnixHandoff(s.config.StateRoot); err != nil || handoff != nil {
		return workerupdate.PreparedCandidate{}, errors.Join(ErrActivationPending, err)
	}
	if err = s.refreshManager(); err != nil {
		return workerupdate.PreparedCandidate{}, err
	}
	if manual {
		return s.currentManager().PrepareManual(ctx, release)
	}
	return s.currentManager().Prepare(ctx, release)
}

// Install persists exact local approval before handing installation to recovery.
func (s *Service) Install(ctx context.Context, approvalID string, force bool) (workerupdate.Result, error) {
	if !approvalIDPattern.MatchString(approvalID) {
		return workerupdate.Result{}, ErrInvalidControl
	}
	return s.queueActivationWithApproval(ctx, approvalID, true, force)
}

func (s *Service) Snapshot() autoupdate.Observation {
	if s == nil || s.scheduler == nil {
		return autoupdate.Observation{}
	}
	return s.scheduler.Snapshot()
}

// Check resolves the signed cohort-eligible release but does not stage or
// activate it. Manual installation is deliberately a distinct control action.
func (s *Service) Check(ctx context.Context) (workerupdate.Result, error) {
	if s == nil || s.currentManager() == nil {
		return workerupdate.Result{}, ErrInvalidConfig
	}
	if err := s.requireCommittedSource(); errors.Is(err, ErrInstallationPending) {
		// No release lookup during an activation: it asks hostd's update gate for the failure domain, which waits
		// behind the held stability check and keeps one of hostd's 8 socket slots for up to 31 minutes; a check
		// every 30 s filled them and the stability gate's next connection failed EPIPE (rollback .12→.13).
		// A terminal-busy deferral holds no stability gate: its checks continue.
		if handoff, err := readUnixHandoff(s.config.StateRoot); err != nil || handoff != nil && !handoff.ActiveTerminalBusy {
			return workerupdate.Result{Version: handoffCandidate(handoff)}, errors.Join(ErrActivationPending, err)
		}
		return s.observeSignedRelease(ctx)
	} else if err != nil {
		return workerupdate.Result{}, err
	}
	lock, err := unixActivationLock(s.config.StateRoot)
	if err != nil {
		return workerupdate.Result{Version: s.currentManager().ActiveVersion()}, err
	}
	handoff, err := readUnixHandoff(s.config.StateRoot)
	if err == nil && handoff == nil {
		err = s.refreshManager()
	}
	// Signed lookups run without the activation lock (see downloadWithResolver).
	if closeErr := lock.Close(); err != nil || closeErr != nil {
		return workerupdate.Result{}, errors.Join(err, closeErr)
	}
	if handoff != nil {
		return workerupdate.Result{Version: handoff.Candidate}, nil
	}
	s.reevaluateActivePolicy(ctx)
	return s.observeSignedRelease(ctx)
}

// lockedNoHandoff runs step under the activation lock when no activation handoff exists.
func (s *Service) lockedNoHandoff(step func() error) error {
	lock, err := unixActivationLock(s.config.StateRoot)
	if err != nil {
		return err
	}
	defer lock.Close()
	if handoff, err := readUnixHandoff(s.config.StateRoot); err != nil || handoff != nil {
		return errors.Join(ErrActivationPending, err)
	}
	return step()
}

// observeSignedRelease only resolves and verifies the signed release metadata. It must
// never call Manager.Check, which performs the full activation transaction
// (including the health-monitoring hold) and made `pb update check` appear
// hung while also unexpectedly installing an update.
func (s *Service) observeSignedRelease(ctx context.Context) (workerupdate.Result, error) {
	result, err := s.scheduler.ObserveCheck(ctx, func(ctx context.Context) (autoupdate.Result, error) {
		workerResult, resolveErr := resolveRelease(ctx, s.currentManager().ActiveVersion(), s.source.Resolve)
		return autoupdate.Result{Version: workerResult.Version}, resolveErr
	})
	return workerupdate.Result{Version: result.Version, Updated: false}, err
}

// HTTPHealth is a bounded local hostd readiness check. The endpoint must be a
// fixed loopback URL supplied by the service definition, not a release index
// or user-controlled redirect. It is evaluated on every hostd heartbeat during
// the monitoring hold, so a merely fenced but unhealthy worker cannot commit.
type HTTPHealth struct {
	Endpoint string
	Client   *http.Client
}

func (h HTTPHealth) Check(ctx context.Context, status hostdproto.Status, _ workerupdate.Release) (resultErr error) {
	if status.State != hostdproto.StateActive || status.WorkerID == "" || status.Epoch == 0 {
		return healthFailure("owner_identity", ErrInvalidConfig)
	}
	if status.LastHeartbeatUnixMilli == 0 {
		return healthFailure("heartbeat_missing", ErrInvalidConfig)
	}
	if time.Since(time.UnixMilli(status.LastHeartbeatUnixMilli)) > 15*time.Second {
		return healthFailure("heartbeat_stale", ErrInvalidConfig)
	}
	parsed, err := url.Parse(h.Endpoint)
	if err != nil || parsed.Scheme != "http" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Path != "/healthz" || net.ParseIP(parsed.Hostname()) == nil || !net.ParseIP(parsed.Hostname()).IsLoopback() {
		return healthFailure("endpoint_invalid", ErrInvalidConfig)
	}
	client := h.Client
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.Endpoint, nil)
	if err != nil {
		return healthFailure("request_invalid", err)
	}
	response, err := client.Do(req)
	if err != nil {
		return healthFailure("transport", err)
	}
	if response.Body == nil {
		return healthFailure("http_body", ErrInvalidConfig)
	}
	defer func() {
		if closeErr := response.Body.Close(); closeErr != nil {
			resultErr = healthFailure("http_body", errors.Join(ErrInvalidConfig, resultErr, closeErr))
		}
	}()
	var body struct {
		Live bool `json:"live"`
	}
	if response.StatusCode >= 300 && response.StatusCode < 400 {
		return healthFailure("http_redirect", ErrInvalidConfig)
	}
	if response.StatusCode != http.StatusOK {
		return healthFailure("http_status", errors.Join(ErrInvalidConfig, errorreport.HTTPStatusFailure(response)))
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, 8<<10))
	if err := decoder.Decode(&body); err != nil {
		return healthFailure("http_body", errors.Join(ErrInvalidConfig, err))
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			err = ErrInvalidConfig
		}
		return healthFailure("http_body", errors.Join(ErrInvalidConfig, err))
	}
	if !body.Live {
		return healthFailure("http_not_live", ErrInvalidConfig)
	}
	return nil
}

func secureRoot(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return &activationFailure{phase: "config", reason: "state_unavailable", cause: errors.Join(ErrInvalidConfig, err)}
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o700 {
		return ErrInvalidConfig
	}
	if owner, ok := info.Sys().(*syscall.Stat_t); !ok || owner.Uid != 0 {
		return ErrInvalidConfig
	}
	return nil
}

// secureChild provisions only a fixed component below an already validated
// root-owned directory. It never follows caller-selected paths or repairs an
// unsafe existing entry.
func secureChild(parent, name string) (string, error) {
	if name == "" || filepath.Base(name) != name {
		return "", ErrInvalidConfig
	}
	path := filepath.Join(parent, name)
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if err := secureRoot(path); err != nil {
		return "", err
	}
	return path, nil
}

func (s *Service) newManager(active workerupdate.Release) (*workerupdate.Manager, error) {
	return s.newManagerForActivation(active, false, false)
}
func (s *Service) newManagerForActivation(active workerupdate.Release, manual, force bool) (*workerupdate.Manager, error) {
	config := s.managerConfig
	config.Active = active
	config.Gate = s.config.ActivationGate
	config.ManualActivation = manual
	config.ForceActivation = force
	return workerupdate.New(config)
}

// A native pending source can serve updater readiness, but committed enrollment
// is required for every release operation. The loader is read afresh so native
// metadata commit enables operations without restarting this process.
func (s *Service) requireCommittedSource() error {
	if s.config.LoadInstalledSource == nil {
		return nil
	}
	source, err := s.config.LoadInstalledSource()
	if err != nil {
		return err
	}
	return source.Validate()
}

func handoffCandidate(handoff *unixActivationHandoff) string {
	if handoff == nil {
		return ""
	}
	return handoff.Candidate
}

// finalizePrepared runs after the durable native commit. Manual pages are best effort.
func (s *Service) finalizePrepared(ctx context.Context, committed installsource.Source) error {
	if s.config.FinalizePrepared != nil {
		if err := s.config.FinalizePrepared(ctx, committed); err != nil {
			return err
		}
	}
	if s.config.RefreshManuals != nil {
		warnManualRefresh(s.config.RefreshManuals(ctx))
	}
	return autoupdate.ClearOwnerMaintenance(filepath.Join(s.config.StateRoot, "owner-maintenance.json"))
}

// closeControlListener closes the control listener after serve may already have closed it on cancellation; the
// second close is an *net.OpError wrapping net.ErrClosed, never the bare sentinel, and is not a shutdown failure.
func closeControlListener(listener net.Listener) error {
	if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return err
	}
	return nil
}
