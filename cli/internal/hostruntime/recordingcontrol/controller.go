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
	ErrNoKey         = errors.New("there is no recording key yet")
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
	PruneRecordings(retention time.Duration, quotaBytes int64) ([]recordings.Meta, error)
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
	// Fetch reads the current policy from Paperboat; Events wakes the controller when it changed.
	Fetch func(context.Context) (wire.Policy, error)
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
	// archiveNext is the earliest next archive attempt, archiveFailures the streak behind it (archiveLoop only).
	archiveNext     time.Time
	archiveFailures int
	// policyNotices counts policy refreshes. The team has no bucket as of notice noBucketAt (archiveLoop only; -1: not
	// known): setting one publishes the policy, so nothing is asked before the next refresh.
	policyNotices atomic.Int64
	noBucketAt    int64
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
	return &Controller{config: config, ledger: ledger, kick: make(chan struct{}, 1), execUnanswered: map[string]time.Time{}, noBucketAt: -1,
		policyFailures: errorreport.Streak{Component: "paperboat-daemon", Operation: "recording", Code: "recording_policy_failed"}}, nil
}

func (c *Controller) wake() {
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

func (c *Controller) request(trigger, actor string, policy Policy) recordings.StartRequest {
	return recordings.StartRequest{Trigger: trigger, ActorAccountID: actor, Key: recordings.Key{Generation: policy.Key.Generation, Public: policy.Key.PublicKey}, QuotaBytes: int64(policy.DiskQuotaMB) << 20}
}

// StartRecording records a session at the request of someone attached to it; name is what they call the terminal.
func (c *Controller) StartRecording(sessionID, name, actorAccountID string) (recordings.State, error) {
	policy := c.config.Policies.Current()
	if err := policy.manualStart(actorAccountID); err != nil {
		return recordings.State{}, err
	}
	request := c.request(recordings.TriggerManual, actorAccountID, policy)
	request.Name = name
	state, err := c.config.Sessions.StartRecording(sessionID, request)
	c.wake()
	return state, err
}

// ExecRecording decides whether a pb exec run, or a terminal opened with --record, is recorded from its first output: a run by someone a rule records is (trigger rule); --record
// (manual) asks for it under the same rule as a terminal's manual start. nil and no error: it is not recorded.
func (c *Controller) ExecRecording(accountID string, manual bool) (*recordings.StartRequest, error) {
	policy := c.config.Policies.Current()
	trigger, actor := recordings.TriggerRule, ""
	switch {
	case accountID != "" && policy.Usable() && policy.Records(accountID):
	case !manual:
		return nil, nil
	default:
		if err := policy.manualStart(accountID); err != nil {
			return nil, err
		}
		trigger, actor = recordings.TriggerManual, accountID
	}
	request := c.request(trigger, actor, policy)
	request.Accounts = []string{accountID}
	return &request, nil
}

// StopRecording ends a session's recording: a manual one by whoever started it or an admin, one an admin
// rule started only by an admin (the team owner is an admin).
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
	if policy := c.config.Policies.Current(); actorAccountID == "" || !starter && !policy.Admin(actorAccountID) {
		return recordings.Meta{}, policy.forbidden()
	}
	meta, err := c.config.Sessions.StopRecording(sessionID, actorAccountID, recordings.ReasonStopped)
	c.wake()
	return meta, err
}

// Attached starts a rule recording when someone a rule records attaches to a session, and reports
// whether it started one.
func (c *Controller) Attached(sessionID, name, accountID string) bool {
	policy := c.config.Policies.Current()
	if !policy.Usable() || !policy.Records(accountID) {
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

// reconcile applies a policy to the running sessions: a team that stopped recording (plan, owner
// team) stops every recording, a rule recording stops when its rule no longer records anyone attached, and people a
// new rule records are recorded from now on.
func (c *Controller) reconcile(policy Policy) {
	for _, snapshot := range c.config.Sessions.List() {
		if snapshot.State != session.Running {
			continue
		}
		if !policy.Enabled && snapshot.Recording != nil {
			_, _ = c.config.Sessions.StopRecording(snapshot.ID, "", recordings.ReasonPolicy)
			continue
		}
		if snapshot.Recording != nil && snapshot.Recording.Trigger == recordings.TriggerRule && !ruleStillRecords(snapshot, policy) {
			_, _ = c.config.Sessions.StopRecording(snapshot.ID, "", recordings.ReasonPolicy)
			continue
		}
		if snapshot.Recording == nil && policy.Usable() {
			for _, participant := range snapshot.Participants {
				if policy.Records(participant.AccountID) {
					_, _ = c.config.Sessions.StartRecording(snapshot.ID, c.request(recordings.TriggerRule, "", policy))
					break
				}
			}
		}
	}
	c.reconcileExecs(policy)
}

// reconcileExecs stops the recordings of running pb exec runs the policy no longer records: every one when the team
// stopped recording, a rule one when no rule records the account that ran it. A run is never recorded half way.
func (c *Controller) reconcileExecs(policy Policy) {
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
	policy, err := c.config.Policies.Replace(fetched)
	if err != nil {
		// ErrKeyUnverified: the team recording key does not follow the pinned key, and this machine does not record.
		c.policyFailures.Fail(ctx, "reconciliation", err)
	} else {
		c.policyFailures.Succeed(ctx)
	}
	if policy.Version != 0 || err == nil {
		c.reconcile(policy)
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
