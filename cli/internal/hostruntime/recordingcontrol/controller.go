package recordingcontrol

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/execprocess"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/offlineaudit"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordings"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	reportInterval = 30 * time.Second
	pruneInterval  = time.Hour
	policyInterval = 5 * time.Minute
)

var (
	// ErrForbidden: the actor may not start or stop this recording.
	ErrForbidden = errors.New("you may not start or stop this recording")
	// ErrOwnerOnly is ErrForbidden on a personal machine.
	ErrOwnerOnly = errors.New("only the machine's owner starts or stops its recordings")
	// ErrPolicyPending: this machine has no recording policy yet.
	ErrPolicyPending = errors.New("this machine has not received its recording policy")
	ErrPlanRequired  = errors.New("the team's plan does not include recordings")
	ErrOff           = errors.New("the machine's team may not record")
	// ErrWorkspaceUnknown: nothing the server said tells which workspace this session is opened in, or that the one asked for
	// allows it.
	ErrWorkspaceUnknown = errors.New("this machine cannot tell which team the session is opened in")
	ErrNoKey            = errors.New("there is no recording key yet")
)

// Code is the terminal protocol's error code for a start or stop refusal.
func Code(err error) string {
	switch {
	case errors.Is(err, session.ErrRecordingUnavailable), errors.Is(err, recordings.ErrStopped):
		return wire.ErrorUnavailable
	case errors.Is(err, recordings.ErrStorage):
		return wire.ErrorStorage
	case errors.Is(err, ErrPolicyPending):
		return wire.ErrorPolicyPending
	case errors.Is(err, ErrPlanRequired):
		return wire.ErrorTeamPlanRequired
	case errors.Is(err, ErrOff):
		return wire.ErrorOff
	case errors.Is(err, ErrWorkspaceUnknown):
		return wire.ErrorWorkspaceUnknown
	case errors.Is(err, ErrNoKey):
		return wire.ErrorKeyUnavailable
	case errors.Is(err, ErrKeyUnverified):
		return wire.ErrorKeyUnverified
	case errors.Is(err, ErrForbidden):
		return wire.ErrorForbidden
	case errors.Is(err, ErrOwnerOnly):
		return wire.ErrorOwnerOnly
	case errors.Is(err, recordings.ErrRecording):
		return wire.ErrorActive
	case errors.Is(err, recordings.ErrNotRecording):
		return wire.ErrorInactive
	case errors.Is(err, session.ErrSessionUnknown), errors.Is(err, session.ErrInvalidTransition):
		return "not_found_or_forbidden"
	default:
		return "unavailable"
	}
}

// Sessions is the part of the session service recordings use.
type Sessions interface {
	List() []session.Snapshot
	Snapshot(sessionID string) (session.Snapshot, error)
	StartRecording(sessionID string, request recordings.StartRequest) (recordings.State, error)
	StopRecording(sessionID, actorAccountID, reason string) (recordings.Meta, error)
	Recordings() ([]recordings.Meta, error)
	PruneRecordings(teamID string, retention time.Duration, quotaBytes int64) ([]recordings.Meta, error)
	CloseInterruptedRecording(recordingID string) (recordings.Meta, error)
	RecordingSegment(recordingID string, index uint32) ([]byte, error)
}

// Executions is the part of the exec service exec recordings use: which runs still go on, and stopping a run's
// recording in the session owner that runs it.
type Executions interface {
	Get(operationID string) (execprocess.ExecutionService, error)
	StopRecording(operationID string) error
}

type Config struct {
	Sessions Sessions
	// Executions is nil on a host whose commands are not recorded.
	Executions Executions
	Policies   *PolicyStore
	// Fetch reads the current policies from Paperboat; Events wakes the controller when it changed.
	Fetch func(context.Context) (wire.Policies, error)
	// Archive and Put copy closed segments to the team bucket; both nil keeps recordings on this machine only.
	Archive Archive
	Put     Put
	// Events wakes a policy refresh; while its stream is healthy that is the only refresh (the server publishes
	// every policy or key change), the 5-minute poll runs only while it is down or the last fetch failed.
	Events interface {
		Changed() <-chan struct{}
		Healthy() bool
	}
	Audit *offlineaudit.Queue
	// LedgerPath holds which recording reports are already in the audit queue.
	LedgerPath string
	Now        func() time.Time
}

type Controller struct {
	config Config
	ledger *ledger
	kick   chan struct{}
	cancel context.CancelFunc
	done   chan struct{}
	// archiveDone closes when archiveLoop returns: uploads never delay the policy and reports in run.
	archiveDone chan struct{}
	// archives is each workspace's archive progress (archiveLoop only).
	archives map[string]*archiveState
	// policyNotices counts policy refreshes (archiveState.noBucketAt).
	policyNotices atomic.Int64
	// execUnanswered is when each open exec recording's session owner first failed to answer, while it keeps failing
	// (report only, under ledger.mu).
	execUnanswered map[string]time.Time
	// policyFailures reports a policy this machine cannot fetch or apply (recordings stop or go stale), once per streak.
	policyFailures errorreport.Streak
	// policyStale: the last fetch failed, and no event repeats what it missed (run only).
	policyStale bool
}

func New(config Config) (*Controller, error) {
	if config.Sessions == nil || config.Policies == nil || config.Audit == nil || config.LedgerPath == "" {
		return nil, errors.New("recording control configuration is incomplete")
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	ledger, err := openLedger(config.LedgerPath)
	if err != nil {
		return nil, err
	}
	return &Controller{config: config, ledger: ledger, kick: make(chan struct{}, 1), execUnanswered: map[string]time.Time{}, archives: map[string]*archiveState{},
		policyFailures: errorreport.Streak{Component: "paperboat-daemon", Operation: "recording", Code: "recording_policy_failed"}}, nil
}

func (c *Controller) wake() {
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

func (c *Controller) request(trigger, actor string, policy Policy) recordings.StartRequest {
	return recordings.StartRequest{TeamID: policy.TeamID, Trigger: trigger, ActorAccountID: actor, Key: recordings.Key{Generation: policy.Key.Generation, Public: policy.Key.PublicKey}, QuotaBytes: int64(policy.DiskQuotaMB) << 20}
}

// sessionWorkspace is the recording scope of a terminal session: what its last signed credential named, which is what
// the session was opened in. It is kept for streams that carry no credential and for policy changes.
func (c *Controller) sessionWorkspace(policies Policies, sessionID string, caller Caller) (string, error) {
	c.ledger.mu.Lock()
	defer c.ledger.mu.Unlock()
	known := c.ledger.Sessions[sessionID]
	if known != "" && !caller.Signed {
		return known, nil
	}
	teamID, err := policies.workspace(caller)
	if teamID != "" && teamID != known {
		c.ledger.Sessions[sessionID] = teamID
		if err := c.ledger.save(); err != nil {
			diagnosticlog.TryWarn("a terminal's workspace could not be saved; a restart may stop recording it")
		}
	}
	return teamID, err
}

// manualPolicy is the policy a manual start in teamID follows, or why there is none to follow.
func manualPolicy(policies Policies, teamID string, err error) (Policy, error) {
	if err == nil && teamID == "" && len(policies) > 0 {
		err = ErrWorkspaceUnknown
	}
	return policies.of(teamID), err
}

// StartRecording records a session at the request of someone attached to it; name is what they call the terminal.
func (c *Controller) StartRecording(sessionID, name string, caller Caller) (recordings.State, error) {
	policies := c.config.Policies.Current()
	teamID, err := c.sessionWorkspace(policies, sessionID, caller)
	policy, err := manualPolicy(policies, teamID, err)
	if err != nil {
		return recordings.State{}, err
	}
	if err := policy.manualStart(caller.AccountID); err != nil {
		return recordings.State{}, err
	}
	request := c.request(recordings.TriggerManual, caller.AccountID, policy)
	request.Name = name
	state, err := c.config.Sessions.StartRecording(sessionID, request)
	c.wake()
	return state, err
}

// ExecRecording decides whether a pb exec run, or a terminal opened with --record, is recorded from its first output, under the
// policy of the workspace it is opened in: a run by someone a rule records is (trigger rule); --record (manual) asks for it
// under the same rule as a terminal's manual start. nil and no error: it is not recorded.
func (c *Controller) ExecRecording(caller Caller, manual bool) (*recordings.StartRequest, error) {
	policies := c.config.Policies.Current()
	teamID, err := policies.workspace(caller)
	if err != nil {
		return nil, err
	}
	policy := policies.of(teamID)
	trigger, actor := recordings.TriggerRule, ""
	switch {
	case caller.AccountID != "" && policy.Usable() && policy.Records(caller.AccountID):
	case !manual:
		return nil, nil
	default:
		if policy, err = manualPolicy(policies, teamID, nil); err != nil {
			return nil, err
		}
		if err := policy.manualStart(caller.AccountID); err != nil {
			return nil, err
		}
		trigger, actor = recordings.TriggerManual, caller.AccountID
	}
	request := c.request(trigger, actor, policy)
	request.Accounts = []string{caller.AccountID}
	return &request, nil
}

// recordingWorkspaces is the workspace of every recording on this machine, by recording id.
func (c *Controller) recordingWorkspaces() (map[string]string, error) {
	metas, err := c.config.Sessions.Recordings()
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(metas))
	for _, meta := range metas {
		out[meta.ID] = meta.TeamID
	}
	return out, nil
}

// StopRecording ends a session's recording: a manual one by whoever started it or an admin of the workspace it belongs
// to, one an admin rule started only by such an admin (the team owner is an admin).
func (c *Controller) StopRecording(sessionID, actorAccountID string) (recordings.Meta, error) {
	snapshot, err := c.config.Sessions.Snapshot(sessionID)
	if err != nil {
		return recordings.Meta{}, err
	}
	current := snapshot.Recording
	if current == nil {
		return recordings.Meta{}, recordings.ErrNotRecording
	}
	starter := current.Trigger == recordings.TriggerManual && current.StartedBy == actorAccountID
	if actorAccountID == "" || !starter {
		workspaces, err := c.recordingWorkspaces()
		if err != nil {
			return recordings.Meta{}, err
		}
		if policy := c.config.Policies.Current().of(workspaces[current.ID]); !policy.Admin(actorAccountID) {
			return recordings.Meta{}, policy.forbidden()
		}
	}
	meta, err := c.config.Sessions.StopRecording(sessionID, actorAccountID, recordings.ReasonStopped)
	c.wake()
	return meta, err
}

// Attached starts a rule recording when someone a rule of the session's workspace records attaches to it, and reports
// whether it started one.
func (c *Controller) Attached(sessionID, name string, caller Caller) bool {
	policies := c.config.Policies.Current()
	teamID, err := c.sessionWorkspace(policies, sessionID, caller)
	policy := policies.of(teamID)
	if err != nil || !policy.Usable() || !policy.Records(caller.AccountID) {
		return false
	}
	snapshot, err := c.config.Sessions.Snapshot(sessionID)
	if err != nil || snapshot.Recording != nil || snapshot.State != session.Running {
		return false
	}
	request := c.request(recordings.TriggerRule, "", policy)
	request.Name = name
	_, err = c.config.Sessions.StartRecording(sessionID, request)
	if err != nil && !errors.Is(err, recordings.ErrRecording) {
		diagnosticlog.TryWarn("a rule recording could not start", "error_code", Code(err))
	}
	c.wake()
	return err == nil
}

// reconcile applies the policies to the running sessions, each session under its own workspace's: a workspace that
// stopped recording (plan, the machine no longer shared there) stops its recordings, a rule recording stops when its rule
// no longer records anyone attached, and people a new rule records are recorded from now on.
func (c *Controller) reconcile(policies Policies) {
	workspaces, err := c.recordingWorkspaces()
	if err != nil {
		return
	}
	for _, snapshot := range c.config.Sessions.List() {
		if snapshot.State != session.Running {
			continue
		}
		if snapshot.Recording != nil {
			teamID, listed := workspaces[snapshot.Recording.ID]
			if !listed {
				continue // it started after the list was read, under these policies or newer ones
			}
			policy := policies.of(teamID)
			if !policy.Enabled || snapshot.Recording.Trigger == recordings.TriggerRule && !ruleStillRecords(snapshot, policy) {
				_, _ = c.config.Sessions.StopRecording(snapshot.ID, "", recordings.ReasonPolicy)
			}
			continue
		}
		c.ledger.mu.Lock()
		policy := policies.of(c.ledger.Sessions[snapshot.ID])
		c.ledger.mu.Unlock()
		if !policy.Usable() {
			continue
		}
		for _, participant := range snapshot.Participants {
			if policy.Records(participant.AccountID) {
				_, _ = c.config.Sessions.StartRecording(snapshot.ID, c.request(recordings.TriggerRule, "", policy))
				break
			}
		}
	}
	c.reconcileExecs(policies)
}

// reconcileExecs stops the recordings of running pb exec runs their workspace's policy no longer records: every one when
// it stopped recording, a rule one when no rule records the account that ran it. A run is never recorded half way.
func (c *Controller) reconcileExecs(policies Policies) {
	if c.config.Executions == nil {
		return
	}
	metas, err := c.config.Sessions.Recordings()
	if err != nil {
		return
	}
	for _, meta := range metas {
		if meta.Kind != wire.KindExec || meta.EndedAt != nil {
			continue
		}
		policy := policies.of(meta.TeamID)
		recorded := slices.ContainsFunc(meta.Accounts, policy.Records)
		if !policy.Enabled || meta.Trigger == recordings.TriggerRule && !recorded {
			if err := c.config.Executions.StopRecording(meta.SessionID); err != nil {
				diagnosticlog.TryInfo("an exec recording could not be stopped for the policy; the next change retries")
			}
		}
	}
}

// execOwnerGrace is how long the session owner running an exec may go unanswering before the exec's open recording
// is closed as interrupted: a dead owner never answers again (its client stays cached), a slow live one answers
// within it.
const execOwnerGrace = 5 * time.Minute

// execEnded reports whether an exec run whose recording is still open is over, or gone with its owner.
func (c *Controller) execEnded(operationID string) bool {
	if c.config.Executions == nil {
		return false
	}
	execution, err := c.config.Executions.Get(operationID)
	if err == nil || !errors.Is(err, session.ErrOwnerUnavailable) {
		delete(c.execUnanswered, operationID)
	}
	switch {
	case err == nil:
		return execution.Snapshot().Result != nil
	case errors.Is(err, execprocess.ErrNotFound):
		return true
	case !errors.Is(err, session.ErrOwnerUnavailable):
		return false
	}
	now := c.config.Now()
	first, seen := c.execUnanswered[operationID]
	if !seen {
		c.execUnanswered[operationID] = now
		return false
	}
	if now.Sub(first) < execOwnerGrace {
		return false
	}
	delete(c.execUnanswered, operationID)
	return true
}

// ruleStillRecords: a rule recording goes on while someone attached is still recorded by the policy; with nobody
// attached it goes on while any account is recorded (the session outlives its viewers).
func ruleStillRecords(snapshot session.Snapshot, policy Policy) bool {
	for _, participant := range snapshot.Participants {
		if policy.Records(participant.AccountID) {
			return true
		}
	}
	return len(snapshot.Participants) == 0 && len(policy.RecordAccounts) > 0
}

func (c *Controller) refreshPolicy(ctx context.Context) {
	c.policyNotices.Add(1)
	if c.config.Fetch == nil {
		return
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	fetched, err := c.config.Fetch(fetchCtx)
	cancel()
	c.policyStale = err != nil
	if err != nil {
		// The cached policy stays.
		if ctx.Err() == nil {
			c.policyFailures.Fail(ctx, "control_request", err)
		}
		return
	}
	policies, err := c.config.Policies.Replace(fetched)
	if err != nil {
		// ErrKeyUnverified: a workspace's recording key does not follow the pinned key, and this machine does not record there.
		c.policyFailures.Fail(ctx, "reconciliation", err)
	} else {
		c.policyFailures.Succeed(ctx)
	}
	if policies != nil || err == nil {
		c.reconcile(policies)
	}
}

// Start runs the controller: the policy on start, on its machine event and every few minutes; the
// reports every 30 s and right after a start or stop; retention every hour.
func (c *Controller) Start(context.Context) error {
	if c.cancel != nil {
		return errors.New("recording control already started")
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.cancel, c.done, c.archiveDone = cancel, make(chan struct{}), make(chan struct{})
	go c.run(ctx)
	go c.archiveLoop(ctx)
	return nil
}

func (c *Controller) Shutdown(ctx context.Context) error {
	if c.cancel == nil {
		return nil
	}
	c.cancel()
	for _, done := range []chan struct{}{c.done, c.archiveDone} {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// pollDue reports whether the periodic policy poll must fetch: without a healthy event stream, or after a failed
// fetch, nothing else would.
func (c *Controller) pollDue() bool {
	return c.policyStale || c.config.Events == nil || !c.config.Events.Healthy()
}

func (c *Controller) run(ctx context.Context) {
	defer safego.Report()
	defer close(c.done)
	var changed <-chan struct{}
	if c.config.Events != nil {
		changed = c.config.Events.Changed()
	}
	reports, policies, prunes := time.NewTicker(reportInterval), time.NewTicker(policyInterval), time.NewTicker(pruneInterval)
	defer reports.Stop()
	defer policies.Stop()
	defer prunes.Stop()
	c.refreshPolicy(ctx)
	c.prune()
	c.report()
	for {
		select {
		case <-ctx.Done():
			return
		case <-changed:
			c.refreshPolicy(ctx)
		case <-policies.C:
			if c.pollDue() {
				c.refreshPolicy(ctx)
			}
		case <-prunes.C:
			c.prune()
		case <-c.kick:
		case <-reports.C:
		}
		c.report()
	}
}
