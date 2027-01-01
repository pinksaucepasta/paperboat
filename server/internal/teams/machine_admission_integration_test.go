package teams

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
)

// A team that asks for approval holds machines members add until an owner or admin accepts them;
// owners and admins add directly, and the setting can be switched off.
func TestPostgresMachineAdmission(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err = db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	suffix := strings.ReplaceAll(time.Now().Format("150405.000000000"), ".", "")
	owner, member2, outsider, team := "ma_owner_"+suffix, "ma_member_"+suffix, "ma_out_"+suffix, "ma-team-"+suffix
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := store.SQL().ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	defer func() {
		clean, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		for _, q := range []string{`ALTER TABLE paperboat.audit_events DISABLE TRIGGER audit_events_append_only`, `DELETE FROM paperboat.audit_events WHERE actor_user_id IN ('` + owner + `','` + member2 + `')`, `DELETE FROM paperboat.user_machines WHERE user_id IN ('` + owner + `','` + member2 + `')`, `DELETE FROM paperboat.control_environments WHERE owner_user_id IN ('` + owner + `','` + member2 + `')`, `DELETE FROM paperboat.billing_workspaces WHERE team_id='` + team + `'`, `DELETE FROM paperboat.teams WHERE team_id='` + team + `'`, `DELETE FROM paperboat.users WHERE id IN ('` + owner + `','` + member2 + `','` + outsider + `')`, `ALTER TABLE paperboat.audit_events ENABLE TRIGGER audit_events_append_only`} {
			if _, e := store.SQL().ExecContext(clean, q); e != nil {
				t.Error(e)
			}
		}
	}()
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT x,x,x||'@invalid.test','active' FROM unnest($1::text[]) x`, []string{owner, member2, outsider})
	s := NewService(store)
	state, err := s.Create(ctx, owner, CreateRequest{OperationID: "create", TeamID: team})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',3,$3,$4)`, "bw_"+team, team, now.Add(-time.Hour), now.Add(time.Hour))
	state, _ = s.Get(ctx, owner, team)
	invitation, err := s.Invite(ctx, owner, team, InviteRequest{OperationID: "invite", ExpectedGeneration: state.Generation, AccountID: member2})
	if err != nil {
		t.Fatal(err)
	}
	if state, err = s.Accept(ctx, member2, invitation.InvitationID, AcceptRequest{OperationID: "accept"}); err != nil {
		t.Fatal(err)
	}
	if !state.ApproveNewMachines {
		t.Fatal("approval must be on by default")
	}
	// "Commands on machines can list ENV names": on by default; only an owner or admin changes it.
	if !state.ENVNamesListable {
		t.Fatal("ENV names listing must be on by default")
	}
	namesOff, namesOn := false, true
	if _, err = s.Mutate(ctx, member2, team, MutationRequest{OperationID: "envnames-member", ExpectedGeneration: state.Generation, Action: "env_names", ENVNamesListable: &namesOff}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a member changed the ENV names setting: %v", err)
	}
	if state, err = s.Mutate(ctx, owner, team, MutationRequest{OperationID: "envnames-owner", ExpectedGeneration: state.Generation, Action: "env_names", ENVNamesListable: &namesOff}); err != nil || state.ENVNamesListable {
		t.Fatalf("owner could not turn ENV names off: listable=%v err=%v", state.ENVNamesListable, err)
	}
	if state, err = s.Mutate(ctx, owner, team, MutationRequest{OperationID: "envnames-owner-on", ExpectedGeneration: state.Generation, Action: "env_names", ENVNamesListable: &namesOn}); err != nil || !state.ENVNamesListable {
		t.Fatalf("owner could not turn ENV names back on: listable=%v err=%v", state.ENVNamesListable, err)
	}
	if _, err = s.Mutate(ctx, owner, team, MutationRequest{OperationID: "envnames-missing", ExpectedGeneration: state.Generation, Action: "env_names"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("env_names without a value: %v", err)
	}
	machine := func(id, user string) string {
		t.Helper()
		id += "_" + suffix
		exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, "env_"+id, user)
		exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state) VALUES($1,$2,$3,'linux','amd64','/workspace','offline','released')`, id, user, "env_"+id)
		return id
	}
	op := 0
	act := func(account string, request MachineRequest) (Team, error) {
		t.Helper()
		op++
		current, err := s.Get(ctx, account, team)
		if err != nil {
			t.Fatal(err)
		}
		request.OperationID, request.ExpectedGeneration = "op"+string(rune('a'+op)), current.Generation
		return s.Machine(ctx, account, team, request)
	}
	setApproval := func(on bool) {
		t.Helper()
		current, err := s.Policy(ctx, owner, team, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.SavePolicy(ctx, owner, team, PolicySaveRequest{Policy: fmt.Sprintf(`{"approve_new_machines": %t}`, on), ExpectedVersion: current.Version}); err != nil {
			t.Fatal(err)
		}
	}
	bound := func(id string) bool {
		var n int
		if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.team_resource_bindings WHERE team_id=$1 AND resource_kind='machine' AND resource_id=$2 AND active`, team, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}

	// A member's machine waits; only the member and the admins see the request.
	m1 := machine("ma_m1", member2)
	state, err = act(member2, MachineRequest{MachineID: m1, Action: "share"})
	if err != nil {
		t.Fatal(err)
	}
	if bound(m1) || len(state.MachineRequests) != 1 || state.MachineRequests[0].State != "pending" || state.MachineRequests[0].RequestedBy != member2 {
		t.Fatalf("a member's machine was not held for approval: bound=%v requests=%+v", bound(m1), state.MachineRequests)
	}
	if len(ViewFor(state, outsider).MachineRequests) != 0 || len(ViewFor(state, owner).MachineRequests) != 1 || len(ViewFor(state, member2).MachineRequests) != 1 {
		t.Fatal("machine requests are visible to the wrong people")
	}
	if _, err = act(member2, MachineRequest{MachineID: m1, Action: "approve"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a member approved their own machine: %v", err)
	}
	// An owner accepts it.
	if state, err = act(owner, MachineRequest{MachineID: m1, Action: "approve"}); err != nil {
		t.Fatal(err)
	}
	if !bound(m1) || len(state.MachineRequests) != 0 {
		t.Fatal("approval did not share the machine")
	}

	// Owners and admins add directly.
	m2 := machine("ma_m2", owner)
	if _, err = act(owner, MachineRequest{MachineID: m2, Action: "share"}); err != nil || !bound(m2) {
		t.Fatalf("an owner's machine waited: %v", err)
	}

	// A refusal is kept for the member, who can ask again or withdraw.
	m3 := machine("ma_m3", member2)
	if _, err = act(member2, MachineRequest{MachineID: m3, Action: "share"}); err != nil {
		t.Fatal(err)
	}
	if state, err = act(owner, MachineRequest{MachineID: m3, Action: "decline"}); err != nil {
		t.Fatal(err)
	}
	if bound(m3) || len(state.MachineRequests) != 1 || state.MachineRequests[0].State != "declined" || state.MachineRequests[0].DecidedBy != owner {
		t.Fatalf("decline not recorded: %+v", state.MachineRequests)
	}
	if state, err = act(member2, MachineRequest{MachineID: m3, Action: "share"}); err != nil || state.MachineRequests[0].State != "pending" {
		t.Fatalf("asking again did not reopen the request: %v", err)
	}
	if state, err = act(member2, MachineRequest{MachineID: m3, Action: "unshare"}); err != nil || len(state.MachineRequests) != 0 {
		t.Fatalf("withdrawing left the request: %v", err)
	}

	// Switching approval off admits members' machines at once.
	setApproval(false)
	m4 := machine("ma_m4", member2)
	if _, err = act(member2, MachineRequest{MachineID: m4, Action: "share"}); err != nil || !bound(m4) {
		t.Fatalf("a machine waited with approval off: %v", err)
	}
	setApproval(true)

	// Whom the policy excepts does not wait, everybody else still does.
	var email string
	if err = store.SQL().QueryRowContext(ctx, `SELECT primary_email FROM paperboat.users WHERE id=$1`, member2).Scan(&email); err != nil {
		t.Fatal(err)
	}
	current, err := s.Policy(ctx, owner, team, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SavePolicy(ctx, owner, team, PolicySaveRequest{Policy: fmt.Sprintf(`{"groups": {"group:trusted": ["user:%s"]}, "approve_new_machines": {"except": ["group:trusted"]}}`, email), ExpectedVersion: current.Version}); err != nil {
		t.Fatal(err)
	}
	if got, e := s.AdmissionFor(ctx, member2, team); e != nil || got != AdmissionAccepted {
		t.Fatalf("an excepted member: %q %v", got, e)
	}
	setApproval(true)
	if got, e := s.AdmissionFor(ctx, member2, team); e != nil || got != AdmissionPending {
		t.Fatalf("no longer excepted: %q %v", got, e)
	}
	for account, want := range map[string]bool{owner: false, member2: true} {
		var waits bool
		if err = store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			return tx.QueryRow(ctx, `SELECT `+WaitsForApprovalSQL+` FROM teams t WHERE t.team_id=$2`, account, team).Scan(&waits)
		}); err != nil || waits != want {
			t.Fatalf("%s waits: %v %v", account, waits, err)
		}
	}

	// The enrollment path follows the same rule.
	m5, m6 := machine("ma_m5", member2), machine("ma_m6", owner)
	for _, c := range []struct{ user, id, want string }{{member2, m5, AdmissionPending}, {owner, m6, AdmissionAccepted}} {
		var got string
		if err = store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			var e error
			got, e = ShareEnrolledMachineTx(ctx, tx, c.user, team, c.id)
			return e
		}); err != nil || got != c.want {
			t.Fatalf("enrollment into the team for %s: %q %v, want %q", c.user, got, err, c.want)
		}
	}
	if bound(m5) || !bound(m6) {
		t.Fatal("enrolled machines were placed against the rule")
	}
	if got, err := s.AdmissionFor(ctx, member2, team); err != nil || got != AdmissionPending {
		t.Fatalf("admission for a member with approval on: %q %v", got, err)
	}
	// Ended entries do not take capacity: a team whose binding rows are full of ended terminal
	// sessions still takes a new machine (paperboat-smoke-paid refused every share at 128 rows,
	// 92 of them inactive).
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation) SELECT $1,'terminal_session','ended_'||g,$2,false,1 FROM generate_series(1,$3::int) g`, team, owner, planlimits.TeamCeiling(planlimits.BrowserTerminals))
	// A deleted tunnel keeps an active binding; it holds no capacity either.
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation) SELECT $1,'tunnel','gone_'||g,$2,true,1 FROM generate_series(1,$3::int) g`, team, owner, planlimits.TeamCeiling(planlimits.Publications))
	m7 := machine("ma_m7", owner)
	if _, err = act(owner, MachineRequest{MachineID: m7, Action: "share"}); err != nil || !bound(m7) {
		t.Fatalf("a team full of ended entries refused a machine: %v", err)
	}
	// A revoked machine leaves the team on any revoke path, and unsharing it afterwards is done,
	// not not_found (paperboat-smoke-paid could never free its revoked machines).
	exec(`UPDATE paperboat.user_machines SET state='revoked',revoked_at=now(),seat_state='released' WHERE id=$1`, m7)
	if bound(m7) {
		t.Fatal("a revoked machine kept its team share")
	}
	if _, err = act(owner, MachineRequest{MachineID: m7, Action: "unshare"}); err != nil {
		t.Fatalf("unsharing a revoked machine: %v", err)
	}
	m8 := machine("ma_m8", member2)
	if state, err = act(member2, MachineRequest{MachineID: m8, Action: "share"}); err != nil || len(state.MachineRequests) == 0 {
		t.Fatalf("pending request for m8: %v", err)
	}
	exec(`UPDATE paperboat.user_machines SET deleted_at=now(),state='deleted' WHERE id=$1`, m8)
	var pending int
	if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.team_machine_requests WHERE machine_id=$1`, m8).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("a deleted machine kept its share request: %d %v", pending, err)
	}
	if _, err = act(owner, MachineRequest{MachineID: "ma_never_" + suffix, Action: "unshare"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unsharing a machine that never was in the team: %v", err)
	}
	exec(`DELETE FROM paperboat.team_resource_bindings WHERE team_id=$1 AND resource_kind='tunnel'`, team)
	// The machine cap is the plan's team machine ceiling (config.PlanLimits), counted over machines only: live shared
	// terminal sessions take none of it, and at the ceiling the refusal names the count, so pb can say "N of N".
	ceiling := planlimits.TeamCeiling(planlimits.Machines)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation) SELECT $1,'terminal_session','live_'||g,$2,true,1 FROM generate_series(1,$3::int) g`, team, owner, planlimits.TeamCeiling(planlimits.BrowserTerminals))
	var active int
	if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.team_resource_bindings WHERE team_id=$1 AND active AND resource_kind='machine'`, team).Scan(&active); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation) SELECT $1,'machine','live_'||g,$2,true,1 FROM generate_series(1,$3::int) g`, team, owner, ceiling-active-1)
	if _, err = act(owner, MachineRequest{MachineID: machine("ma_m9", owner), Action: "share"}); err != nil {
		t.Fatalf("the last machine under the plan ceiling was refused: %v", err)
	}
	_, err = act(owner, MachineRequest{MachineID: machine("ma_m10", owner), Action: "share"})
	var limit *LimitError
	if !errors.As(err, &limit) || !errors.Is(err, ErrLimit) || limit.Used != ceiling || limit.Limit != ceiling || limit.Kind != "machine" {
		t.Fatalf("share at the plan's machine ceiling %d: %v", ceiling, err)
	}
}
