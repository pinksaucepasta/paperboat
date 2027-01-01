package recordingcontrol

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/execprocess"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordings"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
)

// fakeExecutions is the exec service as the controller sees it: running and finished runs, and stopped recordings.
type fakeExecutions struct {
	execprocess.ExecutionService
	running    map[string]bool
	finished   map[string]bool
	unanswered map[string]bool // the session owner running it does not answer
	stopped    []string
}

func (f *fakeExecutions) Get(id string) (execprocess.ExecutionService, error) {
	switch {
	case f.unanswered[id]:
		return nil, fmt.Errorf("exec get: %w", session.ErrOwnerUnavailable)
	case f.running[id]:
		return fakeExecution{}, nil
	case f.finished[id]:
		return fakeExecution{result: &execprocess.Result{Code: 1}}, nil
	}
	return nil, execprocess.ErrNotFound
}
func (f *fakeExecutions) StopRecording(id string) error {
	f.stopped = append(f.stopped, id)
	return nil
}

type fakeExecution struct {
	execprocess.ExecutionService
	result *execprocess.Result
}

func (f fakeExecution) Snapshot() execprocess.Snapshot { return execprocess.Snapshot{Result: f.result} }

func TestExecRecordingDecision(t *testing.T) {
	first := newKey(t, "team_1", 1, nil)
	policy := policyWith(1, first.key)
	controller, _ := testController(t, policy, &fakeSessions{snapshots: map[string]session.Snapshot{}})
	if request, err := controller.ExecRecording(member("watched"), false); err != nil || request == nil || request.Trigger != recordings.TriggerRule || request.ActorAccountID != "" || request.Accounts[0] != "watched" || request.Key.Generation != 1 || request.QuotaBytes != 64<<20 {
		t.Fatalf("a rule's account: %+v, %v", request, err)
	}
	if request, err := controller.ExecRecording(member("watched"), true); err != nil || request.Trigger != recordings.TriggerRule {
		t.Fatalf("--record by a rule's account: %+v, %v", request, err)
	}
	if request, err := controller.ExecRecording(member("dev"), false); err != nil || request != nil {
		t.Fatalf("an unrecorded run: %+v, %v", request, err)
	}
	if request, err := controller.ExecRecording(member("dev"), true); err != nil || request.Trigger != recordings.TriggerManual || request.ActorAccountID != "dev" {
		t.Fatalf("--record with anyone allowed: %+v, %v", request, err)
	}
	policy.Version, policy.ManualStart = 2, wire.ManualStartAdmins
	if _, err := controller.config.Policies.Replace(policies(policy)); err != nil {
		t.Fatal(err)
	}
	if _, err := controller.ExecRecording(member("dev"), true); !errors.Is(err, ErrForbidden) || Code(err) != wire.ErrorForbidden {
		t.Fatalf("--record by a member with admins only: %v", err)
	}
	if request, err := controller.ExecRecording(member("admin"), true); err != nil || request.Trigger != recordings.TriggerManual {
		t.Fatalf("--record by an admin: %+v, %v", request, err)
	}
	policy.Version, policy.Enabled = 3, false
	if _, err := controller.config.Policies.Replace(policies(policy)); err != nil {
		t.Fatal(err)
	}
	if _, err := controller.ExecRecording(member("admin"), true); !errors.Is(err, ErrOff) || Code(err) != wire.ErrorOff {
		t.Fatalf("--record without the plan: %v", err)
	}
	if request, err := controller.ExecRecording(member("watched"), false); err != nil || request != nil {
		t.Fatalf("a rule run without the plan: %+v, %v", request, err)
	}
}

func TestPolicyOffStopsRunningExecRecordings(t *testing.T) {
	first := newKey(t, "team_1", 1, nil)
	now := time.Now().UTC()
	sessions := &fakeSessions{snapshots: map[string]session.Snapshot{}, metas: []recordings.Meta{
		{ID: "rec_00000000-0000-4000-8000-000000000011", TeamID: "team_1", SessionID: "op_rule", Kind: wire.KindExec, Trigger: recordings.TriggerRule, Accounts: []string{"watched"}, KeyGeneration: 1, StartedAt: now},
		{ID: "rec_00000000-0000-4000-8000-000000000012", TeamID: "team_1", SessionID: "op_manual", Kind: wire.KindExec, Trigger: recordings.TriggerManual, StartedBy: "dev", Accounts: []string{"dev"}, KeyGeneration: 1, StartedAt: now},
	}}
	policy := policyWith(1, first.key)
	controller, _ := testController(t, policy, sessions)
	executions := &fakeExecutions{running: map[string]bool{"op_rule": true, "op_manual": true}}
	controller.config.Executions = executions
	controller.reconcile(controller.config.Policies.Current())
	if len(executions.stopped) != 0 {
		t.Fatalf("an unchanged policy stopped %v", executions.stopped)
	}
	// The rule no longer records the account that ran it: its rule recording stops, the manual one goes on.
	policy.Version, policy.RecordAccounts = 2, []string{"other"}
	got, _ := controller.config.Policies.Replace(policies(policy))
	controller.reconcile(got)
	if len(executions.stopped) != 1 || executions.stopped[0] != "op_rule" {
		t.Fatalf("rule removal stopped %v", executions.stopped)
	}
	policy.Version, policy.Enabled = 3, false
	got, _ = controller.config.Policies.Replace(policies(policy))
	controller.reconcile(got)
	if len(executions.stopped) != 3 || executions.stopped[2] != "op_manual" {
		t.Fatalf("policy off stopped %v", executions.stopped)
	}
}

func TestExecRecordingReportsCarryKindCommandRunAsAndExit(t *testing.T) {
	first := newKey(t, "team_1", 1, nil)
	now := time.Now().UTC()
	exit := 4
	sessions := &fakeSessions{snapshots: map[string]session.Snapshot{}, metas: []recordings.Meta{
		{ID: "rec_00000000-0000-4000-8000-000000000021", TeamID: "team_1", SessionID: "op_done", Kind: wire.KindExec, CommandSealed: []byte{1, 2}, RunAs: "deploy", Trigger: recordings.TriggerRule, KeyGeneration: 1, StartedAt: now, EndedAt: &now, EndReason: recordings.ReasonSessionEnded, ExitCode: &exit},
		{ID: "rec_00000000-0000-4000-8000-000000000022", TeamID: "team_1", SessionID: "op_live", Kind: wire.KindExec, CommandSealed: []byte{3}, Trigger: recordings.TriggerRule, KeyGeneration: 1, StartedAt: now},
		{ID: "rec_00000000-0000-4000-8000-000000000023", TeamID: "team_1", SessionID: "op_gone", Kind: wire.KindExec, CommandSealed: []byte{4}, Trigger: recordings.TriggerRule, KeyGeneration: 1, StartedAt: now},
		{ID: "rec_00000000-0000-4000-8000-000000000024", TeamID: "team_1", SessionID: "sess", Trigger: recordings.TriggerRule, KeyGeneration: 1, StartedAt: now},
		{ID: "rec_00000000-0000-4000-8000-000000000025", TeamID: "team_1", SessionID: "sess_over", NameSealed: []byte{5}, CommandSealed: []byte{6}, KeySealed: make([]byte, wire.KeySealedBytes), Trigger: recordings.TriggerRule, KeyGeneration: 1, StartedAt: now, EndedAt: &now, EndReason: recordings.ReasonSessionEnded},
	}}
	controller, queue := testController(t, policyWith(1, first.key), sessions)
	controller.config.Executions = &fakeExecutions{running: map[string]bool{"op_live": true}}
	sessions.snapshots["sess"] = running("dev")
	controller.report()
	byRecording := map[string]map[string]wire.Report{}
	for _, event := range queue.Oldest(100) {
		if err := event.Recording.Validate(event.Kind, time.Now()); err != nil {
			t.Fatalf("invalid %s %+v: %v", event.Kind, event.Recording, err)
		}
		if byRecording[event.Recording.RecordingID] == nil {
			byRecording[event.Recording.RecordingID] = map[string]wire.Report{}
		}
		byRecording[event.Recording.RecordingID][event.Kind] = *event.Recording
	}
	done := byRecording[sessions.metas[0].ID]
	if s := done[wire.KindStarted]; s.Kind != wire.KindExec || string(s.CommandSealed) != "\x01\x02" || s.RunAs != "deploy" || s.SessionID != "op_done" {
		t.Fatalf("started %+v", s)
	}
	if s := done[wire.KindStopped]; s.ExitCode == nil || *s.ExitCode != 4 {
		t.Fatalf("stopped %+v", s)
	}
	if _, stopped := byRecording[sessions.metas[1].ID][wire.KindStopped]; stopped {
		t.Fatal("a running exec's recording was closed")
	}
	if _, stopped := byRecording[sessions.metas[2].ID][wire.KindStopped]; !stopped {
		t.Fatal("a recording whose run is gone was not closed")
	}
	if s := byRecording[sessions.metas[3].ID][wire.KindStarted]; s.Kind != wire.KindTerminal || s.RunAs != "" || s.CommandSealed != nil {
		t.Fatalf("terminal started %+v", s)
	}
	over := byRecording[sessions.metas[4].ID]
	if s := over[wire.KindStarted]; string(s.NameSealed) != "\x05" || string(s.CommandSealed) != "\x06" || len(s.KeySealed) != wire.KeySealedBytes {
		t.Fatalf("named terminal started %+v", s)
	}
	if s := over[wire.KindStopped]; string(s.CommandSealed) != "\x06" || s.NameSealed != nil || s.KeySealed != nil {
		t.Fatalf("named terminal stopped %+v", s)
	}
}

// An exec whose session owner died stays open while the owner fails to answer: closed as interrupted only once it has
// not answered for execOwnerGrace, never while it answers (slowly) in between.
func TestExecRecordingClosedWhenItsOwnerStopsAnswering(t *testing.T) {
	first := newKey(t, "team_1", 1, nil)
	start := time.Now().UTC()
	sessions := &fakeSessions{snapshots: map[string]session.Snapshot{}, metas: []recordings.Meta{
		{ID: "rec_00000000-0000-4000-8000-000000000031", TeamID: "team_1", SessionID: "op_owner", Kind: wire.KindExec, CommandSealed: []byte{1}, Trigger: recordings.TriggerRule, KeyGeneration: 1, StartedAt: start},
	}}
	controller, _ := testController(t, policyWith(1, first.key), sessions)
	executions := &fakeExecutions{running: map[string]bool{"op_owner": true}, unanswered: map[string]bool{"op_owner": true}}
	controller.config.Executions = executions
	at := start
	controller.config.Now = func() time.Time { return at }
	pass := func(after time.Duration, answering bool) bool {
		t.Helper()
		at = start.Add(after)
		executions.unanswered["op_owner"] = !answering
		controller.report()
		return sessions.metas[0].EndedAt != nil
	}
	if pass(0, false) || pass(4*time.Minute, false) {
		t.Fatal("closed before the owner went unanswered for the grace")
	}
	if pass(4*time.Minute+30*time.Second, true) || pass(6*time.Minute, false) || pass(10*time.Minute, false) {
		t.Fatal("a slow owner that answered in between was counted unanswered from its first failure")
	}
	if !pass(11*time.Minute, false) {
		t.Fatal("the recording of an exec whose owner stopped answering was never closed")
	}
}

// A started report Paperboat would refuse is not marked sent: nothing about that recording is reported after it.
func TestSkippedStartedReportIsNotSent(t *testing.T) {
	first := newKey(t, "team_1", 1, nil)
	now := time.Now().UTC()
	sessions := &fakeSessions{snapshots: map[string]session.Snapshot{}, metas: []recordings.Meta{
		{ID: "rec_00000000-0000-4000-8000-000000000041", TeamID: "team_1", SessionID: "op_bad", Kind: wire.KindExec, CommandSealed: []byte{1}, RunAs: "a\tb", Trigger: recordings.TriggerRule, KeyGeneration: 1, StartedAt: now, EndedAt: &now, EndReason: recordings.ReasonSessionEnded},
	}}
	controller, queue := testController(t, policyWith(1, first.key), sessions)
	controller.config.Executions = &fakeExecutions{}
	controller.report()
	controller.report()
	if events := queue.Oldest(100); len(events) != 0 || controller.ledger.Sent[sessions.metas[0].ID] != skippedReport {
		t.Fatalf("queued %d reports, ledger %q", len(events), controller.ledger.Sent[sessions.metas[0].ID])
	}
	sessions.metas = nil // pruned: no deleted report for a recording Paperboat never had
	controller.report()
	if events := queue.Oldest(100); len(events) != 0 || len(controller.ledger.Sent) != 0 {
		t.Fatalf("queued %d reports after the prune, ledger %v", len(events), controller.ledger.Sent)
	}
}

// Each reason a machine does not record has its own code; a personal machine's never names a team's, and someone who may
// not record is told that before anything about the key.
func TestEachRefusalHasItsOwnCode(t *testing.T) {
	first := newKey(t, "team_1", 1, nil)
	for name, c := range map[string]struct {
		change func(*wire.Policy)
		actor  string
		want   string
	}{
		"never fetched": {func(p *wire.Policy) { *p = wire.Policy{} }, "admin", wire.ErrorPolicyPending},
		"no plan":       {func(p *wire.Policy) { p.Enabled, p.Disabled = false, wire.ErrorTeamPlanRequired }, "admin", wire.ErrorTeamPlanRequired},
		"suspended":     {func(p *wire.Policy) { p.Enabled, p.Disabled = false, wire.ErrorOff }, "admin", wire.ErrorOff},
		"no key":        {func(p *wire.Policy) { p.Keys = nil }, "admin", wire.ErrorKeyUnavailable},
		"unverified":    {func(p *wire.Policy) { p.Keys[0].PublicKey = nil }, "admin", wire.ErrorKeyUnverified},
		"member":        {func(p *wire.Policy) { p.ManualStart, p.Keys = wire.ManualStartAdmins, nil }, "dev", wire.ErrorForbidden},
		"not the owner": {func(p *wire.Policy) {
			p.TeamID, p.ManualStart, p.Keys = wire.PersonalScope("admin"), wire.ManualStartAdmins, nil
		}, "dev", wire.ErrorOwnerOnly},
	} {
		policy := policyWith(1, first.key)
		c.change(&policy)
		store, err := OpenPolicyStore(filepath.Join(t.TempDir(), "policy.json"))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = store.Replace(policies(policy))
		if got := Code(store.Current().of(policy.TeamID).manualStart(c.actor)); got != c.want || !wire.StartRefusal(got) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	if Code(recordings.ErrStorage) != wire.ErrorStorage || Code(session.ErrRecordingUnavailable) != wire.ErrorUnavailable {
		t.Error("the recorder's own failures lost their codes")
	}
}
