package controlplane

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/configsync"
)

const (
	teamSyncURL      = "https://git.example.test/acme/config.git"
	teamSyncOtherURL = "https://git.example.test/acme/other.git"
	teamSyncOn       = `,"start":"automatic"`
)

// teamSyncFixture is a team with an owner, an admin and a member. The member added both machines: shared is their own,
// owned belongs to the team. Both are online.
type teamSyncFixture struct {
	*testing.T
	store                                              *db.DB
	service                                            *ConfigAssignmentService
	access                                             *ConfigRepositoryAccessService
	team, owner, admin, member                         string
	shared, owned, sharedEnvironment, ownedEnvironment string
	planned                                            []string // the machines asked, with the account the request names
	refusal                                            string
	revision                                           string
	now                                                time.Time
}

func newTeamSyncFixture(t *testing.T) *teamSyncFixture {
	store := openControlPlaneTestDB(t)
	suffix := uniqueScope(t)
	f := &teamSyncFixture{T: t, store: store, team: fmt.Sprintf("tcs-%x", sha256.Sum256([]byte(t.Name())))[:14], owner: "tcs_owner_" + suffix, admin: "tcs_admin_" + suffix, member: "tcs_member_" + suffix,
		shared: "tcs_shared_" + suffix, owned: "tcs_owned_" + suffix, sharedEnvironment: "tcs_senv_" + suffix, ownedEnvironment: "tcs_oenv_" + suffix,
		revision: strings.Repeat("a", 64), now: time.Now().UTC().Truncate(time.Millisecond)}
	cleanupConfigTeamLifecycleFixture(t, store, []string{f.owner, f.admin, f.member}, []string{f.team, f.team + "x"}, []string{f.sharedEnvironment, f.ownedEnvironment}, []string{f.shared, f.owned})
	for _, user := range []string{f.owner, f.admin, f.member} {
		f.exec(`INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$1,$2,'active')`, user, user+"@example.test")
	}
	f.exec(`INSERT INTO paperboat.teams (team_id,owner_account,generation) VALUES ($1,$2,1)`, f.team, f.owner)
	f.exec(`INSERT INTO paperboat.team_members (team_id,account_id,membership_generation,role,active) VALUES ($1,$2,1,'admin',true),($1,$3,1,'admin',true),($1,$4,1,'member',true)`, f.team, f.owner, f.admin, f.member)
	for machine, environment := range map[string]string{f.shared: f.sharedEnvironment, f.owned: f.ownedEnvironment} {
		f.exec(`INSERT INTO paperboat.control_environments (id,workspace_id,owner_user_id) VALUES ($1,$2,$3)`, environment, "workspace_"+environment, f.member)
		key := enrollmentTestPrivateKey(environment).Public().(ed25519.PublicKey)
		f.exec(`INSERT INTO paperboat.user_machines (id,user_id,environment_id,alias,platform,architecture,workspace_root,public_identity_key,seat_state,state,online,owner_team_id) VALUES ($1,$2,$3,$4,'linux','arm64','/workspace',$5,'occupied','online',true,$6)`,
			machine, f.member, environment, strings.ReplaceAll(machine[:9], "_", "-"), base64.RawURLEncoding.EncodeToString(key), map[bool]any{true: f.team, false: nil}[machine == f.owned])
	}
	f.service = NewConfigAssignmentService(store, audit.NewWriter(store), "warning")
	f.service.clock = func() time.Time { return f.now }
	f.access = NewConfigRepositoryAccessService(store, nil, ConfigRepositoryAccessIssuerFuncs{
		IssueTeam: func(context.Context, int64, string) (ScopedRepositoryCredential, error) {
			return ScopedRepositoryCredential{Token: "team-fixture-token", ExpiresAt: time.Now().Add(time.Hour)}, nil
		},
		ReadSharedWithToken: func(_ context.Context, token, _, _ string) (*configsync.SharedFile, error) {
			return &configsync.SharedFile{Revision: "head", Content: "{}"}, nil
		},
	}, "")
	return f
}

func (f *teamSyncFixture) exec(query string, args ...any) {
	f.Helper()
	if _, err := f.store.SQL().ExecContext(context.Background(), query, args...); err != nil {
		f.Fatalf("%s: %v", query, err)
	}
}

// policy gives every machine of the team the repository; both machines are bound to it.
func (f *teamSyncFixture) policy(url, extra string) {
	f.Helper()
	giveTeamConfigRepository(f.T, f.store, f.team, f.owner, f.member, url, extra, f.shared, f.owned)
}

func (f *teamSyncFixture) plan(_ context.Context, account, machine string, request configsync.PlanRequest) (configsync.Plan, string, error) {
	f.planned = append(f.planned, account+" "+machine)
	if !request.TeamPolicy || request.Mode != configsync.ModePullOnly || request.SharedConfig == nil || request.CloneURL == "" {
		f.Errorf("the machine was asked %+v", request)
	}
	if f.refusal != "" {
		return configsync.Plan{}, f.refusal, nil
	}
	return configsync.Plan{Revision: f.revision, Mode: configsync.ModePullOnly, AutomaticUpdates: true,
		PathRules: []configsync.PathRule{{ID: "shared:zshrc", Source: "shared", RepositoryPath: "zshrc", LocalPath: "~/.zshrc", Kind: "file"}}}, "", nil
}

// run is one turn of the worker, a minute after the one before.
func (f *teamSyncFixture) run() {
	f.Helper()
	f.now = f.now.Add(time.Minute)
	machines, err := f.service.unsettledTeamSyncs(context.Background())
	if err != nil {
		f.Fatal(err)
	}
	for _, machine := range machines { // other tests' machines share the database
		if machine == f.shared || machine == f.owned {
			if err := f.service.reconcileTeamSync(context.Background(), f.access, f.plan, machine); err != nil {
				f.Fatal(err)
			}
		}
	}
}

func (f *teamSyncFixture) assignment(environment string) dbsqlc.ControlConfigAssignment {
	f.Helper()
	assignment, err := f.store.Queries().GetControlConfigAssignment(context.Background(), environment)
	if err != nil && !strings.Contains(err.Error(), "no rows") {
		f.Fatal(err)
	}
	return assignment
}

// syncsFrom is the team whose policy the machine syncs by, "" for none; the machine's own request for its credential agrees.
func (f *teamSyncFixture) syncsFrom(machine string) string {
	f.Helper()
	environment := map[string]string{f.shared: f.sharedEnvironment, f.owned: f.ownedEnvironment}[machine]
	a, team := f.assignment(environment), ""
	if a.ID != "" && !a.RevokedAt.Valid && a.ConsentState == "accepted" && a.Source == ConfigSourceTeamPolicy && a.Mode == ConfigModePullOnly && a.AutomaticUpdates && !a.PushRepositoryID.Valid {
		team = a.AdoptedTeamID.String
	}
	if a.Source == ConfigSourceTeamPolicy && f.eligible(machine, environment) != (team != "") {
		f.Errorf("the machine gets its sync %v, saved: %+v", team == "", a)
	}
	return team
}

func (f *teamSyncFixture) expect(when, machine string, syncing bool) {
	f.Helper()
	if got := f.syncsFrom(machine); got != map[bool]string{true: f.team}[syncing] {
		f.Errorf("%s: syncs from team %q, want syncing %v", when, got, syncing)
	}
}

func (f *teamSyncFixture) eligible(machine, environment string) bool {
	f.Helper()
	found := false
	err := f.store.InTx(context.Background(), func(ctx context.Context, tx *db.Tx) error {
		_, err := tx.Queries().GetEligibleMachineConfigAssignment(ctx, dbsqlc.GetEligibleMachineConfigAssignmentParams{MachineID: machine, EnvironmentID: environment, InstallationGeneration: 1})
		found = err == nil
		return nil
	})
	if err != nil {
		f.Fatal(err)
	}
	return found
}

func (f *teamSyncFixture) requests() []TeamSyncRequest {
	f.Helper()
	requests, err := f.service.TeamSyncRequests(context.Background(), f.member)
	if err != nil {
		f.Fatal(err)
	}
	return requests
}

func (f *teamSyncFixture) answer(accept bool) {
	f.Helper()
	sync, err := teamSyncOf(context.Background(), f.store, f.shared)
	if err != nil {
		f.Fatal(err)
	}
	f.now = f.now.Add(time.Second)
	if err := f.service.AnswerTeamSync(context.Background(), f.member, f.shared, sync.rule.RepositoryID, accept); err != nil {
		f.Fatal(err)
	}
}

// pathsChanged is the machine reporting that the repository's shared file names other paths than were saved.
func (f *teamSyncFixture) pathsChanged(machine, environment string) {
	f.Helper()
	f.now = f.now.Add(time.Second)
	a := f.assignment(environment)
	f.exec(`INSERT INTO paperboat.control_config_sync_statuses(environment_id,repository_id,assignment_id,machine_id,installation_generation,warning_revision,policy_revision,sync_revision,state,error_code,machine_updated_at,observed_at)
 VALUES($1,$2,$3,$4,1,'warning','policy',1,'pending','configuration_changed',$5,$5)
 ON CONFLICT(environment_id) DO UPDATE SET assignment_id=EXCLUDED.assignment_id,repository_id=EXCLUDED.repository_id,error_code=EXCLUDED.error_code,observed_at=EXCLUDED.observed_at`, environment, a.RepositoryID.String, a.ID, machine, f.now)
}

// A machine the team owns starts by itself, goes on when the person who added it is gone, takes changed paths over, and
// stops with the policy. Nobody has to accept, and nobody but the policy decides.
func TestTeamPolicyStartsConfigSyncOnTheTeamsMachine(t *testing.T) {
	f := newTeamSyncFixture(t)
	ctx := context.Background()
	f.policy(teamSyncURL, "")
	f.run()
	f.expect("a rule without sync", f.owned, false)
	f.policy(teamSyncURL, teamSyncOn)
	f.exec(`UPDATE paperboat.user_machines SET online=false,state='offline' WHERE id=$1`, f.owned)
	f.run()
	if f.expect("offline", f.owned, false); len(f.planned) != 0 {
		t.Fatalf("asked %v", f.planned)
	}
	f.exec(`UPDATE paperboat.user_machines SET online=true,state='online' WHERE id=$1`, f.owned)
	f.run()
	f.expect("back online", f.owned, true)
	f.expect("the member's own machine", f.shared, false)
	if len(f.planned) != 1 || f.planned[0] != f.member+" "+f.owned {
		t.Fatalf("asked %v", f.planned)
	}
	f.run()
	if len(f.planned) != 1 {
		t.Fatalf("a running machine was asked again: %v", f.planned)
	}

	// Only owners and admins see it and answer its conflicts; who added it can neither answer, stop nor unhook it.
	statuses := NewConfigStatusService(f.store, nil, 10)
	conflicts := NewConfigConflictService(f.store, nil, audit.NewWriter(f.store))
	for user, manages := range map[string]bool{f.owner: true, f.admin: true, f.member: false} {
		status, err := statuses.AccountInventory(ctx, user, ConfigStatusInventoryOptions{Limit: 10, MachineID: f.owned})
		if err != nil || (len(status.Items) == 1) != manages {
			t.Errorf("%s sees %+v %v", user, status.Items, err)
		}
		if manages && status.Items[0].AdoptedTeamID != f.team {
			t.Errorf("listed under %q", status.Items[0].AdoptedTeamID)
		}
	}
	a := f.assignment(f.ownedEnvironment)
	for name, err := range map[string]error{
		"answer":     f.service.AnswerTeamSync(ctx, f.member, f.owned, a.RepositoryID.String, false),
		"clear":      f.service.Clear(ctx, f.member, f.owned, a.Version),
		"disconnect": f.service.DisconnectRepository(ctx, f.member, a.RepositoryID.String),
	} {
		if !errors.Is(err, ErrAssignmentForbidden) {
			t.Errorf("%s by who added it: %v", name, err)
		}
	}
	f.pathsChanged(f.owned, f.ownedEnvironment)
	f.exec(`UPDATE paperboat.control_config_sync_statuses SET remote_revision='head',error_code=NULL WHERE environment_id=$1`, f.ownedEnvironment)
	force := ConfigConflictResolution{Scope: "config", Action: "force_pull", ExpectedRemoteRevision: "head", Confirmation: "FORCE PULL"}
	if _, err := conflicts.Request(ctx, f.member, f.ownedEnvironment, a.Version, force); !errors.Is(err, ErrConfigConflictResolutionStale) {
		t.Errorf("a member pulled over the team's machine: %v", err)
	}
	if _, err := conflicts.Request(ctx, f.admin, f.ownedEnvironment, a.Version, force); err != nil {
		t.Errorf("an admin pulls over the team's machine: %v", err)
	}
	// machine_manage shows its sync and answers its conflicts. What it syncs with stays the policy's.
	f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT id,99,false,'account',$2,'machine',$3,'machine_manage',int4range(0,65536) FROM paperboat.workspace_policies WHERE team_id=$1`, f.team, f.member, f.owned)
	if status, err := statuses.AccountInventory(ctx, f.member, ConfigStatusInventoryOptions{Limit: 10, MachineID: f.owned}); err != nil || len(status.Items) != 1 {
		t.Errorf("machine_manage sees %+v %v", status.Items, err)
	}
	if _, err := conflicts.Request(ctx, f.member, f.ownedEnvironment, a.Version, force); err != nil {
		t.Errorf("machine_manage answers a conflict: %v", err)
	}
	f.exec(`UPDATE paperboat.control_config_assignments SET mode='bidirectional',push_repository_id=repository_id WHERE id=$1`, a.ID)
	push := ConfigConflictResolution{Scope: "config", Action: "force_push", ExpectedRemoteRevision: "head", Confirmation: "FORCE PUSH"}
	if _, err := conflicts.Request(ctx, f.member, f.ownedEnvironment, a.Version, push); !errors.Is(err, ErrConfigConflictResolutionStale) {
		t.Errorf("machine_manage writes to a repository: %v", err)
	}
	f.exec(`UPDATE paperboat.control_config_assignments SET mode='pull_only',push_repository_id=NULL WHERE id=$1`, a.ID)
	if err := f.service.Clear(ctx, f.member, f.owned, a.Version); !errors.Is(err, ErrAssignmentForbidden) {
		t.Errorf("machine_manage stops the policy's sync: %v", err)
	}
	f.exec(`DELETE FROM paperboat.workspace_policy_rules WHERE rule=99 AND policy_id=(SELECT id FROM paperboat.workspace_policies WHERE team_id=$1)`, f.team)

	f.revision = strings.Repeat("b", 64)
	f.pathsChanged(f.owned, f.ownedEnvironment)
	f.run()
	if a = f.assignment(f.ownedEnvironment); a.ConfigurationRevision != f.revision {
		t.Fatalf("changed paths were not taken over: %+v", a)
	}
	f.expect("changed paths", f.owned, true)

	if err := f.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return teams.RemoveMemberTx(ctx, tx, f.team, f.member) }); err != nil {
		t.Fatal(err)
	}
	if !f.eligible(f.owned, f.ownedEnvironment) {
		t.Error("sync stopped the moment who added it left")
	}
	f.run()
	f.expect("who added it left", f.owned, true)
	f.revision = strings.Repeat("c", 64)
	f.pathsChanged(f.owned, f.ownedEnvironment)
	f.run()
	if a = f.assignment(f.ownedEnvironment); a.ConfigurationRevision != f.revision {
		t.Fatalf("changed paths after who added it left: %+v", a)
	}
	a = f.assignment(f.ownedEnvironment)
	f.exec(`INSERT INTO paperboat.control_config_credentials(jti,operation_key,request_hash,environment_id,machine_id,assignment_id,warning_revision,credential_ciphertext,expires_at)
 VALUES($1::text,$1::text,decode(repeat('01',32),'hex'),$2,$3,$4,'warning',decode('01','hex'),now()+interval '1 hour')`, "running_"+f.owned, f.ownedEnvironment, f.owned, a.ID)
	for _, status := range []string{"suspended", "deleted"} {
		f.exec(`UPDATE paperboat.users SET status=$2 WHERE id=$1`, f.member, status)
		var running bool
		if err := f.store.SQL().QueryRowContext(ctx, `SELECT revoked_at IS NULL FROM paperboat.control_config_credentials WHERE jti=$1`, "running_"+f.owned).Scan(&running); err != nil || !running || !f.eligible(f.owned, f.ownedEnvironment) {
			t.Errorf("who added it is %s: the running sync goes on = %v, %v", status, running, err)
		}
		f.exec(`UPDATE paperboat.users SET status='active' WHERE id=$1`, f.member)
	}
	f.exec(`UPDATE paperboat.users SET status='deleted' WHERE id=$1`, f.member)
	f.exec(`DELETE FROM paperboat.control_config_repositories WHERE owner_user_id=$1`, f.member) // accountdeletion/erase.go
	f.run()
	f.expect("who added it deleted their account", f.owned, true)

	// Another repository moves it; without a plan, without the rule and out of the team it stops. Nothing else ends it.
	f.exec(`INSERT INTO paperboat.team_config_repositories(team_id,external_repository_id,installation_id,display_name,clone_url,default_branch,connected_by) VALUES($1,'77',77,'acme/other',$2,'main',$3)`, f.team, teamSyncOtherURL, f.owner)
	f.policy(teamSyncOtherURL, teamSyncOn)
	if sync, err := teamSyncOf(ctx, f.store, f.owned); err != nil || sync.state != teamSyncStart {
		t.Fatalf("another repository: %+v %v", sync, err)
	}
	f.run()
	f.expect("another repository", f.owned, true)
	f.exec(`UPDATE paperboat.billing_workspaces SET period_start=now()-interval '90 days',period_end=now()-interval '60 days' WHERE team_id=$1`, f.team)
	if f.eligible(f.owned, f.ownedEnvironment) {
		t.Error("a team without a plan goes on until the worker looks")
	}
	f.run()
	f.expect("the plan ended", f.owned, false)
	f.exec(`UPDATE paperboat.billing_workspaces SET period_start=now()-interval '1 hour',period_end=now()+interval '1 hour' WHERE team_id=$1`, f.team)
	f.run()
	f.expect("the plan is back", f.owned, true)
	f.policy(teamSyncOtherURL, "")
	if sync, err := teamSyncOf(ctx, f.store, f.owned); err != nil || sync.mayRead() {
		t.Errorf("switched off it may still read: %+v %v", sync, err)
	}
	f.run()
	f.expect("sync removed from the rule", f.owned, false)
	f.policy(teamSyncOtherURL, teamSyncOn)
	f.run()
	f.expect("on again", f.owned, true)
	f.exec(`UPDATE paperboat.team_resource_bindings SET active=false WHERE team_id=$1 AND resource_id=$2`, f.team, f.owned)
	f.run()
	f.expect("the machine left the team", f.owned, false)
}

// A member's own machine waits for its owner, and asks again only for another repository or branch, or other paths.
func TestTeamPolicyAsksTheOwnerOfTheirOwnMachine(t *testing.T) {
	f := newTeamSyncFixture(t)
	ctx := context.Background()
	f.policy(teamSyncURL, teamSyncOn)
	f.run()
	f.expect("not answered", f.shared, false)
	requests := f.requests()
	if len(requests) != 1 || requests[0].MachineID != f.shared || requests[0].TeamName != f.team || requests[0].RepositoryName != "acme/config" || requests[0].Branch != "main" || requests[0].Changed {
		t.Fatalf("requests = %+v", requests)
	}
	repository := requests[0].RepositoryID
	for name, err := range map[string]error{
		"an admin of the team": f.service.AnswerTeamSync(ctx, f.admin, f.shared, repository, true),
		"the team's owner":     f.service.AnswerTeamSync(ctx, f.owner, f.shared, repository, true),
	} {
		if !errors.Is(err, ErrAssignmentForbidden) {
			t.Errorf("%s accepted for the machine's owner: %v", name, err)
		}
	}
	if err := f.service.AnswerTeamSync(ctx, f.member, f.shared, "cfgrepo_other", true); !errors.Is(err, ErrAssignmentConflict) {
		t.Errorf("accepted a repository that was not asked for: %v", err)
	}
	// The server refuses to save it without the answer, whoever starts it.
	sync, err := teamSyncOf(ctx, f.store, f.shared)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.service.startTeamSync(ctx, f.shared, sync, configsync.Plan{Revision: f.revision, Mode: configsync.ModePullOnly, AutomaticUpdates: true}); !errors.Is(err, ErrAssignmentConflict) {
		t.Errorf("started without an answer: %v", err)
	}

	f.answer(true)
	if sync, err = teamSyncOf(ctx, f.store, f.shared); err != nil || sync.state != teamSyncStart {
		t.Fatalf("accepted: %+v %v", sync, err)
	}
	f.answer(false)
	// A plan that was on its way when the owner said no.
	if err := f.service.startTeamSync(ctx, f.shared, sync, configsync.Plan{Revision: f.revision, Mode: configsync.ModePullOnly, AutomaticUpdates: true}); !errors.Is(err, ErrAssignmentConflict) {
		t.Errorf("started after no: %v", err)
	}
	f.run()
	f.expect("declined", f.shared, false)
	if left := f.requests(); len(left) != 0 {
		t.Fatalf("asked again after no: %+v", left)
	}
	f.policy(teamSyncURL, teamSyncOn+`,"branch":"live"`)
	if again := f.requests(); len(again) != 1 || again[0].Branch != "live" {
		t.Fatalf("another branch: %+v", again)
	}
	f.answer(true)
	f.run()
	f.expect("accepted", f.shared, true)
	f.exec(`UPDATE paperboat.team_config_syncs SET accepted=false WHERE machine_id=$1`, f.shared)
	if f.eligible(f.shared, f.sharedEnvironment) {
		t.Error("the server gives out a sync its owner does not accept")
	}
	f.exec(`UPDATE paperboat.team_config_syncs SET accepted=true WHERE machine_id=$1`, f.shared)
	if len(f.requests()) != 0 {
		t.Error("asked again while it runs")
	}

	f.revision = strings.Repeat("b", 64)
	f.pathsChanged(f.shared, f.sharedEnvironment)
	f.run()
	if a := f.assignment(f.sharedEnvironment); a.ConfigurationRevision == f.revision {
		t.Fatal("changed paths were taken over without the owner")
	}
	if again := f.requests(); len(again) != 1 || !again[0].Changed {
		t.Fatalf("changed paths: %+v", again)
	}
	f.answer(true)
	f.run()
	if a := f.assignment(f.sharedEnvironment); a.ConfigurationRevision != f.revision {
		t.Fatalf("accepted paths: %+v", a)
	}

	f.policy(teamSyncURL, teamSyncOn)
	if sync, err := teamSyncOf(ctx, f.store, f.shared); err != nil || sync.mayRead() {
		t.Errorf("another branch may be read before the owner answered: %+v %v", sync, err)
	}
	f.run()
	f.expect("another branch, not answered", f.shared, false)
	f.answer(true)
	f.run()
	f.expect("another branch, accepted", f.shared, true)

	// Stop syncing takes it back.
	if _, err := f.service.RemoveConsent(ctx, f.member, f.shared, 999); !errors.Is(err, ErrAssignmentConflict) {
		t.Errorf("stopped with an old version: %v", err)
	}
	if _, err := f.service.RemoveConsent(ctx, f.member, f.shared, f.assignment(f.sharedEnvironment).Version); err != nil {
		t.Fatal(err)
	}
	f.run()
	f.expect("taken back", f.shared, false)
	if len(f.requests()) != 0 {
		t.Error("asked again after it was taken back")
	}

	// Shared again is asked again; `pb config unassign` without a sync declines.
	f.exec(`UPDATE paperboat.team_resource_bindings SET active=false WHERE team_id=$1 AND resource_id=$2`, f.team, f.shared)
	f.exec(`UPDATE paperboat.team_resource_bindings SET active=true WHERE team_id=$1 AND resource_id=$2`, f.team, f.shared)
	if len(f.requests()) != 1 {
		t.Fatal("shared again it was not asked")
	}
	f.answer(true)
	f.run()
	f.expect("shared again and accepted", f.shared, true)
	f.exec(`UPDATE paperboat.team_resource_bindings SET active=false WHERE team_id=$1 AND resource_id=$2`, f.team, f.shared)
	if f.eligible(f.shared, f.sharedEnvironment) {
		t.Error("it goes on after it left the team")
	}
	f.run()
	f.expect("no longer shared", f.shared, false)
}

func TestTeamPolicySyncUnassignDeclinesAndApplyAccepts(t *testing.T) {
	f := newTeamSyncFixture(t)
	ctx := context.Background()
	f.policy(teamSyncURL, teamSyncOn)
	if err := f.service.Clear(ctx, f.member, f.shared, 0); err != nil {
		t.Fatal(err)
	}
	if len(f.requests()) != 0 {
		t.Fatal("pb config unassign did not decline")
	}
	if err := f.service.Clear(ctx, f.member, f.shared, 0); !errors.Is(err, ErrAssignmentInvalid) {
		t.Errorf("nothing left to answer: %v", err)
	}
	rule, err := f.service.MachineRule(ctx, f.member, f.shared)
	if err != nil || rule.Start != "automatic" {
		t.Fatalf("%+v %v", rule, err)
	}
	apply := func(repository string, automatic bool) (dbsqlc.ControlConfigAssignment, error) {
		return f.service.ConfigureProjection(ctx, f.member, f.shared, repository, "", ConfigModePullOnly, automatic, "", f.assignment(f.sharedEnvironment).Version, nil, nil, testConfigurationRevision, ConfigSourceTeamPolicy)
	}
	if _, err := apply(rule.RepositoryID, false); !errors.Is(err, ErrAssignmentConflict) {
		t.Errorf("applied without automatic updates: %v", err)
	}
	applied, err := apply(rule.RepositoryID, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.AcceptConsent(ctx, f.member, f.shared, "warning", applied.Version); err != nil {
		t.Fatal(err)
	}
	f.expect("pb config sync apply", f.shared, true)
	f.run()
	f.expect("the worker leaves it", f.shared, true)
}

// The machine's own choice and the owner's Personal rule come first, unless the team's rule allows no other repository.
func TestTeamPolicySyncComesAfterTheOwnersChoice(t *testing.T) {
	f := newTeamSyncFixture(t)
	ctx := context.Background()
	own, err := f.service.ConnectRepository(ctx, f.member, "git", "https://git.example.test/me/dotfiles.git", "")
	if err != nil {
		t.Fatal(err)
	}
	f.policy(teamSyncURL, teamSyncOn)
	f.exec(`INSERT INTO paperboat.workspace_policies(owner_account,version,source,digest) VALUES($1,1,$2,'sha256:x')`, f.member, `{"config_sync":[{"dst":["machine:*"],"repository":"#`+own.ID+` dotfiles"}]}`)
	if got := f.requests(); len(got) != 0 {
		t.Errorf("a Personal rule comes first: %+v", got)
	}
	f.run()
	f.expect("their Personal rule does not reach the team's machine", f.owned, true)
	f.policy(teamSyncURL, teamSyncOn+`,"allow_other_repository":false`)
	if got := f.requests(); len(got) != 1 {
		t.Errorf("no other repository allowed: %+v", got)
	}
	f.exec(`DELETE FROM paperboat.workspace_policies WHERE owner_account=$1`, f.member)
	f.policy(teamSyncURL, teamSyncOn)
	chosen, err := assignConfigTestProjection(f.service, ctx, f.member, f.shared, own.ID, ConfigModePullOnly, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.AcceptConsent(ctx, f.member, f.shared, "warning", chosen.Version); err != nil {
		t.Fatal(err)
	}
	if got := f.requests(); len(got) != 0 {
		t.Errorf("the machine's own choice comes first: %+v", got)
	}
	f.policy(teamSyncURL, teamSyncOn+`,"allow_other_repository":false`)
	if got := f.requests(); len(got) != 1 {
		t.Errorf("its own choice where no other is allowed: %+v", got)
	}
	f.answer(true)
	f.run()
	f.expect("accepted over its own choice", f.shared, true)
}

// Only the owning team's policy and only a repository that team connected count, and what a person has to fix is said.
func TestTeamPolicySyncIsTheOwningTeamsAndSaysWhyNot(t *testing.T) {
	f := newTeamSyncFixture(t)
	other := f.otherTeam()
	giveTeamConfigRepository(t, f.store, other, f.admin, f.member, teamSyncURL, teamSyncOn)
	f.policy(teamSyncURL, "")
	f.run()
	f.expect("another team's rule", f.owned, false)
	f.expect("another team's rule", f.shared, false)
	// Even bound by mistake, a machine the team owns is not another team's.
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, other, f.owned, f.member)
	f.run()
	f.expect("another team's rule on the bound machine", f.owned, false)

	failure := func() string {
		status, err := NewConfigStatusService(f.store, nil, 10).AccountInventory(context.Background(), f.admin, ConfigStatusInventoryOptions{Limit: 10, MachineID: f.owned})
		if err != nil || len(status.Items) != 1 {
			t.Fatalf("%+v %v", status.Items, err)
		}
		return status.Items[0].TeamFailure
	}
	f.policy(teamSyncOtherURL, teamSyncOn)
	f.run()
	if f.expect("a repository the team did not connect", f.owned, false); !strings.Contains(failure(), "not connected") {
		t.Errorf("failure = %q", failure())
	}
	f.policy(teamSyncOtherURL, "")
	f.run()
	if failure() != "" {
		t.Errorf("no rule starts it any more, failure = %q", failure())
	}
	f.policy(teamSyncURL, teamSyncOn)
	f.refusal = "config path rule shared:x: outside_home"
	f.now = f.now.Add(teamSyncRefusedRetry)
	f.run()
	if f.expect("the machine refused", f.owned, false); failure() != f.refusal {
		t.Errorf("failure = %q", failure())
	}
	f.refusal, f.now = "", f.now.Add(teamSyncRefusedRetry)
	f.run()
	if f.expect("fixed", f.owned, true); failure() != "" {
		t.Errorf("failure = %q", failure())
	}
}

// otherTeam is a second team the member is in; its ID sorts after the first one's.
func (f *teamSyncFixture) otherTeam() string {
	f.Helper()
	other := f.team + "x"
	f.exec(`INSERT INTO paperboat.teams (team_id,owner_account,generation) VALUES ($1,$2,1)`, other, f.admin)
	f.exec(`INSERT INTO paperboat.team_members (team_id,account_id,membership_generation,role,active) VALUES ($1,$2,1,'admin',true),($1,$3,1,'member',true)`, other, f.admin, f.member)
	return other
}

// answerFor answers the request of one team, which has to be there.
func (f *teamSyncFixture) answerFor(team string, accept bool) {
	f.Helper()
	for _, request := range f.requests() {
		if request.TeamID == team {
			f.now = f.now.Add(time.Second)
			if err := f.service.AnswerTeamSync(context.Background(), f.member, request.MachineID, request.RepositoryID, accept); err != nil {
				f.Fatal(err)
			}
			return
		}
	}
	f.Fatalf("team %s does not ask: %+v", team, f.requests())
}

// A machine syncs from one place. Another team's rule asks its owner and never stops or replaces what runs by itself.
func TestAnotherTeamsRuleOnlyAsksWhileOneRuns(t *testing.T) {
	f := newTeamSyncFixture(t)
	other := f.otherTeam()
	giveTeamConfigRepository(t, f.store, other, f.admin, f.member, teamSyncOtherURL, teamSyncOn, f.shared)
	f.answerFor(other, true)
	f.run()
	if got := f.syncsFrom(f.shared); got != other {
		t.Fatalf("accepted, syncs from %q", got)
	}
	f.policy(teamSyncURL, teamSyncOn)
	for range 2 {
		f.run()
		if got := f.syncsFrom(f.shared); got != other {
			t.Fatalf("another team's rule took it: syncs from %q", got)
		}
	}
	if got := f.requests(); len(got) != 1 || got[0].TeamID != f.team {
		t.Fatalf("requests = %+v", got)
	}
	running := f.assignment(f.sharedEnvironment).RepositoryID.String
	if from := f.requests()[0].Replaces; from == nil || from.RepositoryID != running || from.Name != "acme/config" || from.Branch != "main" {
		t.Errorf("the request names %+v as what it replaces", from)
	}
	if facts, err := f.service.Warning(context.Background(), f.member, f.shared); err != nil || facts.SyncsFrom == nil || facts.SyncsFrom.RepositoryID != running {
		t.Errorf("the start's terms name %+v %v", facts.SyncsFrom, err)
	}
	if rule, err := f.service.MachineRule(context.Background(), f.member, f.shared); err != nil || rule.TeamID != f.team {
		t.Errorf("pb config sync apply would accept %+v %v", rule, err)
	}
	f.answerFor(f.team, true)
	f.run()
	f.expect("switched", f.shared, true)
	if got := f.requests(); len(got) != 0 {
		t.Errorf("the team that was left asks again: %+v", got)
	}
	f.policy(teamSyncURL, "")
	f.run()
	if got := f.syncsFrom(f.shared); got != "" {
		t.Errorf("the team that was left started again by itself: %q", got)
	}
}

func TestADeclinedTeamDoesNotHideAnother(t *testing.T) {
	f := newTeamSyncFixture(t)
	other := f.otherTeam()
	f.policy(teamSyncURL, teamSyncOn)
	giveTeamConfigRepository(t, f.store, other, f.admin, f.member, teamSyncOtherURL, teamSyncOn, f.shared)
	// With two asking, the status names the one pb config sync apply and unassign answer.
	status, err := NewConfigStatusService(f.store, nil, 10).AccountInventory(context.Background(), f.member, ConfigStatusInventoryOptions{Limit: 10, MachineID: f.shared})
	if err != nil || len(f.requests()) != 2 || len(status.Items) != 1 || status.Items[0].TeamRequest == nil || status.Items[0].TeamRequest.TeamID != f.team {
		t.Fatalf("two teams ask: %+v %v", status.Items, err)
	}
	f.answerFor(f.team, false)
	f.answerFor(other, true)
	f.run()
	if got := f.syncsFrom(f.shared); got != other {
		t.Errorf("syncs from %q", got)
	}
	if got := f.requests(); len(got) != 0 {
		t.Errorf("the declined team asks again: %+v", got)
	}
}

// Choosing another repository by hand takes the earlier yes back: after that one is stopped, the owner is asked again.
func TestOwnChoiceTakesTheAcceptanceBack(t *testing.T) {
	for name, stop := range map[string]func(*teamSyncFixture, int64) error{
		"Stop syncing": func(f *teamSyncFixture, version int64) error {
			_, err := f.service.RemoveConsent(context.Background(), f.member, f.shared, version)
			return err
		},
		"pb config unassign": func(f *teamSyncFixture, version int64) error {
			return f.service.Clear(context.Background(), f.member, f.shared, version)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTeamSyncFixture(t)
			f.policy(teamSyncURL, teamSyncOn)
			f.answerFor(f.team, true)
			f.run()
			f.expect("accepted", f.shared, true)
			own := f.chooseOwn()
			f.run()
			if a := f.assignment(f.sharedEnvironment); a.RepositoryID.String != own || a.ConsentState != "accepted" || len(f.requests()) != 0 {
				t.Fatalf("their own choice: %+v", a)
			}
			if err := stop(f, f.assignment(f.sharedEnvironment).Version); err != nil {
				t.Fatal(err)
			}
			f.run()
			f.expect("stopped", f.shared, false)
			if got := f.requests(); len(got) != 1 {
				t.Errorf("requests = %+v", got)
			}
		})
	}
}

// chooseOwn has the member sync the shared machine from their own repository.
func (f *teamSyncFixture) chooseOwn() string {
	f.Helper()
	ctx := context.Background()
	own, err := f.service.ConnectRepository(ctx, f.member, "git", "https://git.example.test/me/dotfiles.git", "")
	if err != nil {
		f.Fatal(err)
	}
	f.now = f.now.Add(time.Second)
	chosen, err := assignConfigTestProjection(f.service, ctx, f.member, f.shared, own.ID, ConfigModePullOnly, "", f.assignment(f.sharedEnvironment).Version)
	if err != nil {
		f.Fatal(err)
	}
	if _, err := f.service.AcceptConsent(ctx, f.member, f.shared, "warning", chosen.Version); err != nil {
		f.Fatal(err)
	}
	return own.ID
}

// A team that refuses other repositories still asks before it replaces what the owner runs, and stopping that one is no
// answer to the team.
func TestRefusingOthersReplacesTheOwnersSyncOnlyAfterTheirYes(t *testing.T) {
	f := newTeamSyncFixture(t)
	own := f.chooseOwn()
	f.policy(teamSyncURL, teamSyncOn+`,"allow_other_repository":false`)
	f.run()
	a := f.assignment(f.sharedEnvironment)
	if a.RepositoryID.String != own || a.ConsentState != "accepted" || a.RevokedAt.Valid || len(f.requests()) != 1 || f.requests()[0].Replaces == nil {
		t.Fatalf("replaced without their yes: %+v %+v", a, f.requests())
	}
	if err := f.service.Clear(context.Background(), f.member, f.shared, a.Version); err != nil {
		t.Fatal(err)
	}
	if got := f.requests(); len(got) != 1 {
		t.Errorf("stopping their own sync answered the team: %+v", got)
	}
	f.answerFor(f.team, true)
	f.run()
	f.expect("accepted", f.shared, true)
}

// A team that refuses other repositories holds another team's sync, and takes its place only after the owner's yes.
func TestRefusingOthersHoldsAnotherTeamsSync(t *testing.T) {
	f := newTeamSyncFixture(t)
	ctx, other := context.Background(), f.otherTeam()
	giveTeamConfigRepository(t, f.store, other, f.admin, f.member, teamSyncOtherURL, teamSyncOn, f.shared)
	f.answerFor(other, true)
	f.run()
	f.policy(teamSyncURL, teamSyncOn+`,"allow_other_repository":false`)
	f.run()
	if sync, err := teamSyncOf(ctx, f.store, f.shared); err != nil || sync.state != teamSyncHeld || sync.mayRead() || f.syncsFrom(f.shared) != other {
		t.Fatalf("held: %+v %v", sync, err)
	}
	request := f.requests()[0]
	f.answerFor(f.team, false)
	if rule, err := f.service.MachineRule(ctx, f.member, f.shared); err != nil || rule.TeamID != f.team || rule.AllowOtherRepository {
		t.Errorf("the rule that refuses is not the one shown: %+v %v", rule, err)
	}
	if err := f.service.AnswerTeamSync(ctx, f.member, f.shared, request.RepositoryID, true); err != nil {
		t.Fatal(err)
	}
	if got := f.syncsFrom(f.shared); got != "" {
		t.Errorf("the team that was left still syncs: %q", got)
	}
	f.run()
	f.expect("switched", f.shared, true)
}

// On a machine a team owns only that team's policy counts.
func TestOnlyTheOwningTeamsPolicyCountsOnItsMachine(t *testing.T) {
	f := newTeamSyncFixture(t)
	other := f.otherTeam()
	refusing := teamSyncOn + `,"allow_other_repository":false`
	giveTeamConfigRepository(t, f.store, other, f.admin, f.member, teamSyncOtherURL, refusing, f.owned)
	f.exec(`INSERT INTO paperboat.workspace_policies(owner_account,version,source,digest) VALUES($1,1,$2,'sha256:x')`, f.member, `{"config_sync":[{"dst":["machine:*"],"repository":"#gone dotfiles"}]}`)
	f.run()
	if got := f.syncsFrom(f.owned); got != "" || len(f.requests()) != 0 {
		t.Errorf("started by %q, asked %+v", got, f.requests())
	}
	f.policy(teamSyncURL, teamSyncOn)
	f.run()
	f.expect("the owning team's rule", f.owned, true)
	f.policy(teamSyncURL, "")
	f.run()
	f.expect("the owning team's rule is off", f.owned, false)
}
