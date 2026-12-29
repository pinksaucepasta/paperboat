package recordings

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/pinksaucepasta/paperboat/shared/sessionname"
	"github.com/pinksaucepasta/paperboat/shared/teambucket"
)

const testIssuer = "https://api.example.test"

type fixture struct {
	t                        *testing.T
	ctx                      context.Context
	store                    *db.DB
	s                        *Service
	signer                   *mint.Provider
	teams                    *teams.Service
	team                     string
	owner, admin, member, bo string
	prod, dev                string
	sharing                  map[string][]byte
}

func newFixture(t *testing.T) *fixture {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("isolated PostgreSQL DSN required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	t.Cleanup(cancel)
	if err = db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	signer, err := mint.NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	x := strings.ReplaceAll(time.Now().UTC().Format("150405.000000000"), ".", "")
	f := &fixture{t: t, ctx: ctx, store: store, signer: signer, teams: teams.NewService(store), team: "rec-" + x,
		owner: "ro_" + x, admin: "ra_" + x, member: "rm_" + x, bo: "rb_" + x, prod: "mprod_" + x, dev: "mdev_" + x, sharing: map[string][]byte{}}
	cfg := config.Recordings{MachineRetentionDays: 30, DiskQuotaMB: 2048, MaxKeyGenerations: 3}
	f.s = New(store, cfg, signer, testIssuer)
	f.s.sharingKeys = func(_ context.Context, _ *db.Tx, accounts []string) (map[string][]byte, error) {
		out := map[string][]byte{}
		for _, a := range accounts {
			if k := f.sharing[a]; k != nil {
				out[a] = k
			}
		}
		return out, nil
	}
	users := []string{f.owner, f.admin, f.member, f.bo}
	for _, u := range users {
		f.sharing[u] = random(t, hybridkem.PublicKeySize)
	}
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT u,u,u||'@example.test','active' FROM unnest($1::text[]) u`, users)
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, f.team, f.owner)
	for _, u := range users {
		f.exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,$1,'recordings test','desktop','linux',ARRAY['machines:connect'],'active',now(),now())`, "cli_"+u, u)
	}
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'admin',true),($1,$4,1,'member',true),($1,$5,1,'member',true)`, f.team, f.owner, f.admin, f.member, f.bo)
	for _, m := range [][2]string{{f.prod, "prod"}, {f.dev, "dev"}} {
		f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,owner_team_id) VALUES($1,$2,$1,$3,'linux','amd64','/w','online','occupied',true,$4)`, m[0], f.owner, m[1], f.team)
		f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, f.team, m[0], f.owner)
	}
	t.Cleanup(func() {
		c, done := context.WithTimeout(context.Background(), 20*time.Second)
		defer done()
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.team_resource_bindings WHERE team_id=$1`, f.team)
		for _, table := range []string{"session_recordings", "recording_key_grants", "recording_keys"} { // no cascade from teams: a scope is a text
			_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.`+table+` WHERE team_id=$1`, f.team)
		}
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.user_machines WHERE id=ANY($1)`, []string{f.prod, f.dev})
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.teams WHERE team_id=$1`, f.team)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.cli_client_sessions WHERE user_id=ANY($1)`, users)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.users WHERE id=ANY($1)`, users)
	})
	return f
}

func (f *fixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.store.SQL().ExecContext(f.ctx, q, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) paid() {
	f.exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',4,now()-interval '1 hour',now()+interval '1 hour')`, "bw-"+f.team, f.team)
}

func (f *fixture) policy(source string) error {
	f.t.Helper()
	cur, err := f.teams.Policy(f.ctx, f.owner, f.team, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	req := teams.PolicySaveRequest{Policy: source, ExpectedVersion: cur.Version}
	_, err = f.teams.SavePolicy(f.ctx, f.owner, f.team, req)
	var unconfirmed *teams.PolicyUnconfirmedError
	if errors.As(err, &unconfirmed) {
		req.Confirm = unconfirmed.Confirm
		_, err = f.teams.SavePolicy(f.ctx, f.owner, f.team, req)
	}
	return err
}

// machinePolicy is the policy of a machine that has one workspace.
func (f *fixture) machinePolicy(machine string) recording.Policy {
	f.t.Helper()
	p := f.machinePolicies(machine)
	if len(p) != 1 {
		f.t.Fatalf("%s has %d policies, want one: %+v", machine, len(p), p)
	}
	return p[0]
}

func (f *fixture) machinePolicies(machine string) []recording.Policy {
	f.t.Helper()
	p, err := f.s.MachinePolicies(f.ctx, machine)
	if err != nil {
		f.t.Fatal(err)
	}
	return p.Workspaces
}

func (f *fixture) topic(machine string) int64 {
	var g int64
	_ = f.store.SQL().QueryRowContext(f.ctx, `SELECT coalesce((SELECT generation FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='recording_policy'),0)`, machine).Scan(&g)
	return g
}

func random(t *testing.T, n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func newKey(t *testing.T, team string, gen int64, previous ed25519.PrivateKey) (recording.Key, ed25519.PrivateKey) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k := recording.Key{Generation: gen, PublicKey: random(t, hybridkem.PublicKeySize), SigningPublicKey: pub}
	if previous != nil {
		k.RotationSignature = ed25519.Sign(previous, recording.RotationMessage(team, gen, k.PublicKey, k.SigningPublicKey, k.ResetPublicKey))
	}
	return k, priv
}

// native is a CLI replay request from the member's client session.
func (f *fixture) native() recording.ReplayRequest {
	return recording.ReplayRequest{CLIClientSessionID: "cli_" + f.member}
}

func (f *fixture) grant(account string) recording.Grant {
	return recording.Grant{AccountID: account, SharingPublicKey: f.sharing[account], Sealed: sealed(account)}
}

const recID = "rec_01234567-89ab-cdef-0123-456789abcdef"

// The whole server side of a recording: the Teams gate, who is recorded where, the key's pin and signed rotation,
// the index fed by the machine, the list, and replay only with permission, a sealed copy and the audit event first.
func TestPostgresRecordingsEndToEnd(t *testing.T) {
	f := newFixture(t)
	source := `{"tags": {"tag:prod": ["machine:prod"]}, "rules": [
		{"src": ["role:member"], "dst": ["tag:prod"], "allow": ["record"]},
		{"src": ["user:` + f.bo + `@example.test"], "dst": ["tag:prod"], "deny": ["record"]},
		{"src": ["user:` + f.member + `@example.test"], "dst": ["machine:prod"], "allow": ["recording_view"]}]}`

	// Not on the Team plan: recording rules are refused and machines record nothing.
	var invalid *teams.PolicyInvalidError
	if err := f.policy(source); !errors.As(err, &invalid) || invalid.Errors[0].Code != "team_plan_required" {
		t.Fatalf("policy without Teams = %v, want team_plan_required", err)
	}
	if p := f.machinePolicy(f.prod); p.Enabled || len(p.RecordAccounts) != 0 {
		t.Fatalf("unpaid policy = %+v", p)
	}
	if p := f.machinePolicy(f.prod); p.Enabled || p.Disabled != recording.ErrorTeamPlanRequired {
		t.Fatalf("unpaid policy = %+v", p)
	}
	if _, err := f.s.KeyState(f.ctx, f.owner, f.team); !errors.Is(err, ErrNeedsTeam) {
		t.Fatalf("KeyState unpaid = %v", err)
	}

	f.paid()
	if err := f.policy(source); err != nil {
		t.Fatal(err)
	}
	p := f.machinePolicy(f.prod)
	if !p.Valid() {
		t.Fatalf("server policy fails the client check: %+v", p)
	}
	// role:member covers every member; bo's deny exempts them.
	if want := []string{f.admin, f.member, f.owner}; !p.Enabled || p.TeamID != f.team || !slices.Equal(p.RecordAccounts, sorted(want)) || len(p.Keys) != 0 {
		t.Fatalf("policy = %+v, want record %v", p, want)
	}
	if !slices.Equal(p.AdminAccounts, sorted([]string{f.owner, f.admin})) || p.ManualStart != recording.ManualStartAnyone || p.RetentionDays != 30 {
		t.Fatalf("policy = %+v", p)
	}
	if d := f.machinePolicy(f.dev); len(d.RecordAccounts) != 0 {
		t.Fatalf("dev is not tagged prod: %+v", d)
	}

	for account, may := range map[string]bool{f.owner: true, f.admin: true, f.member: false} {
		if ks, err := f.s.KeyState(f.ctx, account, f.team); err != nil || ks.CanCreate != may {
			t.Fatalf("%s KeyState.CanCreate = %v, %v", account, ks.CanCreate, err)
		}
	}
	f.exec(`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=owner_account WHERE team_id=$1`, f.team)
	if p := f.machinePolicy(f.prod); p.Enabled || p.Disabled != recording.ErrorOff {
		t.Fatalf("suspended policy = %+v", p)
	}
	f.exec(`UPDATE paperboat.teams SET suspended=false,suspended_at=NULL,suspended_by=NULL WHERE team_id=$1`, f.team)

	// Key generation 1: admins only, sealed for at least one viewer; viewers are who recording_view names.
	k1, s1 := newKey(t, f.team, 1, nil)
	if _, err := f.s.CreateKey(f.ctx, f.member, f.team, recording.KeyCreate{Key: k1, Grants: []recording.Grant{f.grant(f.member)}}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member CreateKey = %v", err)
	}
	if _, err := f.s.CreateKey(f.ctx, f.owner, f.team, recording.KeyCreate{Key: k1, Grants: []recording.Grant{f.grant(f.bo)}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("grant to a non-viewer = %v", err)
	}
	before := f.topic(f.prod)
	if _, err := f.s.CreateKey(f.ctx, f.owner, f.team, recording.KeyCreate{Key: k1, Grants: []recording.Grant{f.grant(f.member)}}); err != nil {
		t.Fatal(err)
	}
	if f.topic(f.prod) <= before {
		t.Fatal("creating the key did not move the machines' recording_policy topic")
	}
	if v1 := f.machinePolicy(f.prod); len(v1.Keys) != 1 || v1.Version == p.Version {
		t.Fatalf("policy after key = %+v", v1)
	}
	// A rotation not signed by the current key is refused; a signed one is accepted with the previous key sealed.
	forged, _ := newKey(t, f.team, 2, nil)
	forged.RotationSignature = random(t, 64)
	if _, err := f.s.CreateKey(f.ctx, f.owner, f.team, recording.KeyCreate{Key: forged, SealedPrevious: sealed("p"), Grants: []recording.Grant{f.grant(f.member)}}); !errors.Is(err, ErrKeyConflict) {
		t.Fatalf("forged rotation = %v", err)
	}
	k2, _ := newKey(t, f.team, 2, s1)
	if _, err := f.s.CreateKey(f.ctx, f.owner, f.team, recording.KeyCreate{Key: k2, SealedPrevious: sealed("gen1-sealed-to-gen2"), Grants: []recording.Grant{f.grant(f.member)}}); err != nil {
		t.Fatal(err)
	}
	if keys := f.machinePolicy(f.prod).Keys; len(keys) != 2 || !recording.VerifyRotation(f.team, keys[0], keys[1]) {
		t.Fatalf("policy keys = %+v", keys)
	}

	// The machine reports a recording started with generation 1 (it had not seen the rotation yet).
	now := time.Now().UTC()
	apply := func(machine, kind string, r recording.Report) {
		t.Helper()
		if err := r.Validate(kind, now); err != nil {
			t.Fatal(err)
		}
		if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error { return ApplyReportTx(ctx, tx, machine, kind, r) }); err != nil {
			t.Fatal(err)
		}
	}
	started := recording.Report{RecordingID: recID, TeamID: f.team, SessionID: "sess_1", Trigger: recording.TriggerRule, KeyGeneration: 1, Accounts: []string{f.member}, StartedAt: now}
	apply(f.prod, recording.KindStarted, started)
	apply(f.prod, recording.KindStarted, started) // a retried upload changes nothing
	apply(f.dev, recording.KindStopped, recording.Report{RecordingID: recID, Reason: recording.ReasonError, EndedAt: now})
	apply(f.prod, recording.KindStopped, recording.Report{RecordingID: recID, Reason: recording.ReasonSessionEnded, Accounts: []string{f.admin}, Bytes: 4096, Segments: 2, EndedAt: now})

	list, err := f.s.List(f.ctx, f.admin, f.team, Filter{MachineID: f.prod})
	if err != nil || list.Total != 1 || len(list.Recordings) != 1 {
		t.Fatalf("admin list = %+v, %v", list, err)
	}
	r := list.Recordings[0]
	if r.State != "ended" || r.Bytes != 4096 || r.Segments != 2 || r.MachineName != "prod" || !slices.Equal(r.Accounts, sorted([]string{f.admin, f.member})) {
		t.Fatalf("recording = %+v (another machine's stop must not apply)", r)
	}
	if l, err := f.s.List(f.ctx, f.bo, f.team, Filter{}); err != nil || l.Total != 0 {
		t.Fatalf("bo without recording_view sees %+v, %v", l, err)
	}
	if l, err := f.s.List(f.ctx, f.member, f.team, Filter{}); err != nil || l.Total != 1 {
		t.Fatalf("viewer list = %+v, %v", l, err)
	}

	// Replay: only with recording_view (owner and admins too), only with a copy sealed to the current vault.
	if _, err := f.s.Replay(f.ctx, f.admin, recID, f.native()); !errors.Is(err, ErrForbidden) {
		t.Fatalf("admin without a rule replays: %v", err)
	}
	// A holder reads its own copy of the current generation (to seal for later viewers); a member without one does not.
	if ks, err := f.s.KeyState(f.ctx, f.member, f.team); err != nil || ks.MyKey == nil || ks.MyKey.Generation != 2 || !bytes.Equal(ks.MyKey.Sealed, sealed(f.member)) {
		t.Fatalf("holder KeyState.MyKey = %+v, %v", ks.MyKey, err)
	}
	hasGrant := func(account string) bool {
		t.Helper()
		ks, err := f.s.KeyState(f.ctx, f.owner, f.team)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range ks.Viewers {
			if v.AccountID == account {
				return v.HasGrant
			}
		}
		t.Fatalf("%s is not among the viewers %+v", account, ks.Viewers)
		return false
	}
	if !hasGrant(f.member) {
		t.Fatal("the viewer sealed for the current generation must have HasGrant")
	}
	if ks, err := f.s.KeyState(f.ctx, f.bo, f.team); err != nil || ks.MyKey != nil {
		t.Fatalf("member without a grant KeyState.MyKey = %+v, %v", ks.MyKey, err)
	}
	f.sharing[f.member] = random(t, hybridkem.PublicKeySize) // the member reset their vault: the old copy no longer opens
	if _, err := f.s.Replay(f.ctx, f.member, recID, f.native()); !errors.Is(err, ErrKeyPending) {
		t.Fatalf("stale copy = %v", err)
	}
	if ks, err := f.s.KeyState(f.ctx, f.member, f.team); err != nil || ks.MyKey != nil {
		t.Fatalf("copy sealed to the old vault returned: %+v, %v", ks.MyKey, err)
	}
	if hasGrant(f.member) {
		t.Fatal("a copy sealed to the old vault key still counts as granted")
	}
	if err := f.s.PutGrants(f.ctx, f.member, f.team, recording.GrantsPut{Generation: 2, Grants: []recording.Grant{f.grant(f.member)}}); err != nil {
		t.Fatal(err)
	}
	out, err := f.s.Replay(f.ctx, f.member, recID, f.native())
	if err != nil {
		t.Fatal(err)
	}
	if out.MachineID != f.prod || out.KeyGeneration != 1 || out.ViewerKey.Generation != 2 || len(out.Chain) != 1 || string(out.Chain[0].SealedPrevious) != string(sealed("gen1-sealed-to-gen2")) || out.TeamID != f.team {
		t.Fatalf("replay = %+v", out)
	}
	claims, err := f.signer.VerifyCredential(out.Ticket, testIssuer, recording.CredentialClass, time.Now())
	if err != nil || claims.MachineID != f.prod || claims.AccountID != f.member || claims.WorkspaceID != f.team || claims.ResourceID != recID || claims.ResourceKind != recording.ResourceKind ||
		claims.CLIClientSessionID != "cli_"+f.member {
		t.Fatalf("ticket claims = %+v, %v", claims, err)
	}
	var audited int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.audit_events WHERE event_type='recording.replayed' AND resource_id=$1 AND actor_user_id=$2 AND metadata->>'recording_id'=$3 AND idempotency_key=$2||':'||$4`, f.team, f.member, recID, claims.JTI).Scan(&audited); err != nil || audited != 1 {
		t.Fatalf("replay audit events = %d, %v", audited, err)
	}

	// The CLI endpoint is admitted to the machine for the ticket's lifetime under the ticket's jti.
	var admitted int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.recording_native_admissions WHERE id=$1 AND native_cli_session_id=$2 AND machine_id=$3 AND expires_at>now()`, claims.JTI, "cli_"+f.member, f.prod).Scan(&admitted); err != nil || admitted != 1 {
		t.Fatalf("native admissions = %d, %v", admitted, err)
	}
	if _, err := f.s.Replay(f.ctx, f.member, recID, recording.ReplayRequest{CLIClientSessionID: "cli_" + f.bo}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("replay through another account's client = %v", err)
	}
	if _, err := f.s.Replay(f.ctx, f.member, recID, recording.ReplayRequest{CLIClientSessionID: "cli_" + f.member, BrowserPublicKeySHA256: "x"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("both forms at once = %v", err)
	}
	// The browser form returns the key material without a machine ticket (the browser ticket comes from the gateway),
	// after its own audit event.
	browser, err := f.s.Replay(f.ctx, f.member, recID, recording.ReplayRequest{BrowserPublicKeySHA256: "browser-key-digest"})
	if err != nil || browser.Ticket != "" || browser.ViewerKey.Generation != 2 {
		t.Fatalf("browser replay = %+v, %v", browser, err)
	}
	// A member who does not own the machine pins the machine owner's transport root, not their own.
	if team, machine, owner, err := f.s.ResolveReplay(f.ctx, f.member, recID); err != nil || team != f.team || machine != f.prod || owner != f.owner {
		t.Fatalf("ResolveReplay = %q %q %q %v", team, machine, owner, err)
	}
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.audit_events WHERE event_type='recording.replayed' AND resource_id=$1 AND actor_user_id=$2`, f.team, f.member).Scan(&audited); err != nil || audited != 2 {
		t.Fatalf("replay audit events = %d, %v", audited, err)
	}
	// Losing recording_view removes the copy (history is not re-encrypted); deletion on the machine ends replay.
	if err := f.policy(`{"rules": [{"src": ["role:member"], "dst": ["machine:*"], "allow": ["record"]}]}`); err != nil {
		t.Fatal(err)
	}
	var grants int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.recording_key_grants WHERE team_id=$1`, f.team).Scan(&grants); err != nil || grants != 0 {
		t.Fatalf("grants after losing recording_view = %d, %v", grants, err)
	}
	if _, err := f.s.Replay(f.ctx, f.member, recID, f.native()); !errors.Is(err, ErrForbidden) {
		t.Fatalf("replay after losing the rule = %v", err)
	}
	apply(f.prod, recording.KindDeleted, recording.Report{RecordingID: recID, Reason: recording.ReasonRetention})
	if l, _ := f.s.List(f.ctx, f.owner, f.team, Filter{SessionID: "sess_1", Deleted: true}); l.Total != 1 || l.Recordings[0].State != recording.StateDeleted {
		t.Fatalf("deleted recording = %+v", l)
	}
	if l, _ := f.s.List(f.ctx, f.owner, f.team, Filter{SessionID: "sess_1"}); l.Total != 0 || len(l.Recordings) != 0 {
		t.Fatalf("a deleted recording is listed without being asked for: %+v", l)
	}

	// Admins-only manual start, and a role change, move the topic.
	before = f.topic(f.prod)
	if err := f.policy(`{"recording_start": "admins"}`); err != nil {
		t.Fatal(err)
	}
	if p := f.machinePolicy(f.prod); p.ManualStart != recording.ManualStartAdmins || f.topic(f.prod) <= before {
		t.Fatalf("settings not applied or not published: %+v", p)
	}
	before = f.topic(f.prod)
	f.exec(`UPDATE paperboat.team_members SET role='admin' WHERE team_id=$1 AND account_id=$2`, f.team, f.bo)
	if f.topic(f.prod) <= before || !slices.Contains(f.machinePolicy(f.prod).AdminAccounts, f.bo) {
		t.Fatal("a role change did not reach the machines")
	}
}

// sealed is a stand-in sealed bundle of the real size, marked with who it is for.
func sealed(mark string) []byte {
	out := make([]byte, recording.SealedBytes)
	copy(out, mark)
	return out
}

func sorted(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)
	return out
}

// One machine in its owner's Personal and in two teams at once: every workspace has its own policy, and a recording is
// indexed, listed and replayed in the one its session was opened in alone. The machine cannot put a recording into a team
// it is not in, nor one the server knows was opened elsewhere.
func TestPostgresRecordingsStayInTheirWorkspace(t *testing.T) {
	f := newFixture(t)
	shared, other := "mshared_"+f.team, "aaa-"+f.team
	personal := personalScope(f.member) // f.member owns the machine
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online) VALUES($1,$2,$1,'shared','linux','amd64','/w','online','occupied',true)`, shared, f.member)
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, other, f.owner)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, other, f.owner, f.member)
	f.exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',4,now()-interval '1 hour',now()+interval '1 hour')`, "bw-"+other, other)
	t.Cleanup(func() {
		c := context.Background()
		_, _ = f.store.SQL().ExecContext(c, `DELETE FROM paperboat.team_resource_bindings WHERE resource_id=$1`, shared)
		for _, table := range []string{"session_recordings", "recording_key_grants", "recording_keys"} {
			_, _ = f.store.SQL().ExecContext(c, `DELETE FROM paperboat.`+table+` WHERE team_id=ANY($1)`, []string{other, personal})
		}
		_, _ = f.store.SQL().ExecContext(c, `DELETE FROM paperboat.user_machine_terminal_sessions WHERE user_machine_id=$1`, shared)
		_, _ = f.store.SQL().ExecContext(c, `DELETE FROM paperboat.user_machines WHERE id=$1`, shared)
		_, _ = f.store.SQL().ExecContext(c, `DELETE FROM paperboat.teams WHERE team_id=$1`, other)
	})
	f.paid()
	if p := f.machinePolicy(shared); !p.Valid() || !p.Enabled || p.TeamID != personal || p.ManualStart != recording.ManualStartAdmins || !slices.Equal(p.AdminAccounts, []string{f.member}) {
		t.Fatalf("a machine shared with no team: %+v", p)
	}
	before := f.topic(shared)
	for _, team := range []string{f.team, other} {
		f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, team, shared, f.member)
	}
	if f.topic(shared) <= before {
		t.Fatal("sharing the machine did not move its recording_policy topic")
	}
	if err := f.policy(`{"rules": [{"src": ["role:member"], "dst": ["machine:shared"], "allow": ["record", "exec"]}, {"src": ["role:member"], "dst": ["machine:shared"], "allow": ["recording_view"]}]}`); err != nil {
		t.Fatal(err)
	}
	for scope, account := range map[string]string{f.team: f.owner, other: f.owner, personalWorkspace: f.member} {
		name := scope
		if scope == personalWorkspace {
			name = personal
		}
		before = f.topic(shared)
		key, _ := newKey(t, name, 1, nil)
		grants := []recording.Grant{f.grant(account)}
		if scope == other { // it lets nobody replay yet, so its key would have no holder
			f.exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest) VALUES($1,1,'{}','test')`, other)
			f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports) SELECT id,0,false,'account',$2,'machine',$3,'recording_view','[1,65536)' FROM paperboat.workspace_policies WHERE team_id=$1`, other, f.owner, shared)
		}
		if _, err := f.s.CreateKey(f.ctx, account, scope, recording.KeyCreate{Key: key, Grants: grants}); err != nil {
			t.Fatalf("%s: %v", scope, err)
		}
		if f.topic(shared) <= before {
			t.Fatalf("the key of %s did not reach the machine", scope)
		}
	}
	policies := map[string]recording.Policy{}
	for _, p := range f.machinePolicies(shared) {
		if !p.Valid() || !p.Enabled || len(p.Keys) != 1 {
			t.Fatalf("policy %+v", p)
		}
		policies[p.TeamID] = p
	}
	if len(policies) != 3 || !slices.Contains(policies[f.team].RecordAccounts, f.member) || !slices.Contains(policies[f.team].ExecAccounts, f.bo) || len(policies[f.team].TerminalAccounts) != 0 ||
		len(policies[personal].RecordAccounts) != 0 || len(policies[personal].TerminalAccounts)+len(policies[personal].ExecAccounts) != 0 || len(policies[other].RecordAccounts) != 0 {
		t.Fatalf("one workspace's rules reached another: %+v", policies)
	}

	// The server's own record of these terminals: one opened in Personal, one in f.team.
	for id, team := range map[string]any{"umts_p" + f.team: nil, "umts_t" + f.team: f.team, sessionname.OfflinePrefix + f.team: nil, sessionname.OfflinePrefix + "t" + f.team: f.team} {
		f.exec(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,owner_team_id,name) VALUES($1,$2,$3,$4,$1)`, id, shared, f.member, team)
	}
	now := time.Now().UTC()
	record := func(scope, session, kind string) string {
		t.Helper()
		id := "rec_" + uuid.NewString()
		r := recording.Report{RecordingID: id, TeamID: scope, SessionID: session, Kind: kind, Trigger: recording.TriggerRule, KeyGeneration: 1, Accounts: []string{f.member}, StartedAt: now}
		if err := r.Validate(recording.KindStarted, now); err != nil {
			t.Fatal(err)
		}
		f.apply(shared, recording.KindStarted, r)
		return id
	}
	mine := []string{record(personal, "umts_p"+f.team, recording.KindTerminal), record(personal, "op_mine", recording.KindExec)}
	theirs := []string{record(f.team, "umts_t"+f.team, recording.KindTerminal), record(f.team, "op_team", recording.KindExec),
		record(f.team, sessionname.OfflinePrefix+f.team, recording.KindTerminal)} // registered later, without its workspace
	others := []string{record(other, "op_other", recording.KindExec)}
	refused := []string{
		record(f.team, "umts_p"+f.team, recording.KindTerminal), // opened in Personal
		record(personal, "umts_t"+f.team, recording.KindTerminal),
		record(personal, sessionname.OfflinePrefix+"t"+f.team, recording.KindTerminal), // registered in f.team
		record(personalScope(f.bo), "op_x", recording.KindExec),                        // not the machine's owner
		record("zz-"+f.team, "op_y", recording.KindExec),                               // no such team
	}
	listed := func(account, workspace string) []string {
		t.Helper()
		list, err := f.s.List(f.ctx, account, workspace, Filter{})
		if err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, r := range list.Recordings {
			ids = append(ids, r.ID)
		}
		return sorted(ids)
	}
	for _, c := range []struct {
		account, workspace string
		want               []string
	}{{f.member, personalWorkspace, mine}, {f.member, f.team, theirs}, {f.bo, f.team, theirs}, {f.owner, f.team, theirs}, {f.owner, other, others}, {f.bo, personalWorkspace, nil}, {f.owner, personalWorkspace, nil}} {
		if got := listed(c.account, c.workspace); !slices.Equal(got, sorted(append([]string{}, c.want...))) {
			t.Errorf("%s in %s lists %v, want %v", c.account, c.workspace, got, c.want)
		}
	}
	for _, id := range append(refused, mine...) {
		for _, account := range []string{f.bo, f.owner, f.admin} { // members and owners of both teams
			if _, err := f.s.Replay(f.ctx, account, id, recording.ReplayRequest{CLIClientSessionID: "cli_" + account}); !errors.Is(err, ErrNotFound) {
				t.Errorf("%s replays %s: %v", account, id, err)
			}
		}
	}
	if _, err := f.s.Replay(f.ctx, f.bo, others[0], recording.ReplayRequest{CLIClientSessionID: "cli_" + f.bo}); !errors.Is(err, ErrNotFound) {
		t.Errorf("a member of one team replays the other's: %v", err)
	}
	if out, err := f.s.Replay(f.ctx, f.member, mine[0], f.native()); err != nil || out.TeamID != personal {
		t.Errorf("the owner's own replay: %+v, %v", out, err)
	}

	// Unshared from one team, the machine keeps the others' policies and takes no new recording of that one.
	f.exec(`UPDATE paperboat.team_resource_bindings SET active=false WHERE team_id=$1 AND resource_id=$2`, other, shared)
	if p := f.machinePolicies(shared); len(p) != 2 || p[0].TeamID != personal || p[1].TeamID != f.team {
		t.Fatalf("policies after leaving one team: %+v", p)
	}
	record(other, "op_late", recording.KindExec)
	if got := listed(f.owner, other); !slices.Equal(got, []string{}) && !slices.Equal(got, others) {
		t.Fatalf("a team the machine left got a recording: %v", got)
	}
}

// Free and Pro (no Team plan): the owner's own key ring records and replays a personal machine, nobody else sees it.
func TestPostgresPersonalRecordings(t *testing.T) {
	f := newFixture(t)
	mine := "mmine_" + f.team
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online) VALUES($1,$2,$1,'mine','linux','amd64','/w','online','occupied',true)`, mine, f.member)
	t.Cleanup(func() {
		c := context.Background()
		_, _ = f.store.SQL().ExecContext(c, `DELETE FROM paperboat.session_recordings WHERE machine_id=$1`, mine)
		_, _ = f.store.SQL().ExecContext(c, `DELETE FROM paperboat.recording_key_grants WHERE team_id=$1`, personalScope(f.member))
		_, _ = f.store.SQL().ExecContext(c, `DELETE FROM paperboat.recording_keys WHERE team_id=$1`, personalScope(f.member))
		_, _ = f.store.SQL().ExecContext(c, `DELETE FROM paperboat.user_machines WHERE id=$1`, mine)
	})
	scope := personalScope(f.member)
	if ks, err := f.s.KeyState(f.ctx, f.member, personalWorkspace); err != nil || ks.Key != nil || !ks.CanCreate || len(ks.Viewers) != 1 || ks.Viewers[0].AccountID != f.member {
		t.Fatalf("personal KeyState before a key = %+v, %v", ks, err)
	}
	before := f.topic(mine)
	k1, _ := newKey(t, scope, 1, nil)
	if _, err := f.s.CreateKey(f.ctx, f.member, personalWorkspace, recording.KeyCreate{Key: k1, Grants: []recording.Grant{f.grant(f.bo)}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a copy for someone else's vault = %v, want ErrInvalid", err)
	}
	if _, err := f.s.CreateKey(f.ctx, f.member, personalWorkspace, recording.KeyCreate{Key: k1, Grants: []recording.Grant{f.grant(f.member)}}); err != nil {
		t.Fatal(err)
	}
	if f.topic(mine) <= before {
		t.Fatal("creating the personal key did not move the machine's recording_policy topic")
	}
	p := f.machinePolicy(mine)
	if !p.Valid() || !p.Enabled || p.TeamID != scope || len(p.Keys) != 1 || p.ManualStart != recording.ManualStartAdmins || !slices.Equal(p.AdminAccounts, []string{f.member}) || len(p.RecordAccounts) != 0 {
		t.Fatalf("personal machine policy = %+v", p)
	}
	if ks, err := f.s.KeyState(f.ctx, f.member, personalWorkspace); err != nil || ks.MyKey == nil || !ks.Viewers[0].HasGrant {
		t.Fatalf("personal KeyState = %+v, %v", ks, err)
	}

	now := time.Now().UTC()
	report := recording.Report{RecordingID: recID, TeamID: scope, SessionID: "sess_p", Trigger: recording.TriggerManual, KeyGeneration: 1, ActorAccountID: f.member, Accounts: []string{f.member}, StartedAt: now}
	if err := report.Validate(recording.KindStarted, now); err != nil {
		t.Fatal(err)
	}
	if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		return ApplyReportTx(ctx, tx, mine, recording.KindStarted, report)
	}); err != nil {
		t.Fatal(err)
	}
	if l, err := f.s.List(f.ctx, f.member, personalWorkspace, Filter{}); err != nil || l.Total != 1 || l.Recordings[0].ID != recID {
		t.Fatalf("owner list = %+v, %v", l, err)
	}
	if l, err := f.s.List(f.ctx, f.bo, personalWorkspace, Filter{}); err != nil || l.Total != 0 {
		t.Fatalf("another account listed the owner's recordings: %+v, %v", l, err)
	}
	if _, err := f.s.Replay(f.ctx, f.bo, recID, recording.ReplayRequest{CLIClientSessionID: "cli_" + f.bo}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another account's replay = %v, want ErrNotFound", err)
	}
	out, err := f.s.Replay(f.ctx, f.member, recID, f.native())
	if err != nil {
		t.Fatal(err)
	}
	claims, err := f.signer.VerifyCredential(out.Ticket, testIssuer, recording.CredentialClass, time.Now())
	if out.TeamID != scope || out.MachineID != mine || out.ViewerKey.Generation != 1 || err != nil || claims.WorkspaceID != personalWorkspace || claims.AccountID != f.member {
		t.Fatalf("personal replay = %+v, claims %+v, %v", out, claims, err)
	}
	var audited int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.audit_events WHERE event_type='recording.replayed' AND resource_id=$1 AND actor_user_id=$1 AND metadata->>'recording_id'=$2`, f.member, recID).Scan(&audited); err != nil || audited != 1 {
		t.Fatalf("personal replay audit events = %d, %v", audited, err)
	}
	if _, err := f.s.Replay(f.ctx, f.member, recID, recording.ReplayRequest{Source: recording.SourceBucket}); !errors.Is(err, ErrNoBucket) && !errors.Is(err, ErrNotArchived) {
		t.Fatalf("bucket replay of a personal recording = %v, want no bucket", err)
	}
	upload := teambucket.UploadRequest{Segments: []teambucket.Segment{{Bytes: 100, SHA256: strings.Repeat("ab", 32)}}}
	if _, err := f.s.UploadURLs(f.ctx, mine, recID, upload); !errors.Is(err, ErrPersonal) {
		t.Fatalf("upload of a personal recording = %v, want ErrPersonal", err)
	}
	if _, err := f.s.UploadURLs(f.ctx, f.prod, recID, upload); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another machine's upload of a personal recording = %v, want ErrNotFound", err)
	}
}

// Replacing a key nobody holds: the team owner's reset, signed by the reset key generation 1 pinned (the owner's ENV
// vault writer key, as the server records it), is stored and machines can follow it; an admin's, one signed by anyone
// else, or one that carries a previous bundle is refused. Without a sealed previous bundle the recordings made before
// can no longer be opened by anyone: replay says the key is unavailable.
func TestPostgresRecordingKeyResetIsTheOwnersAndLeavesOldRecordingsUnreadable(t *testing.T) {
	f := newFixture(t)
	ownerPub, owner, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f.s.writerKey = func(_ context.Context, _ *db.Tx, account string) ([]byte, error) {
		if account == f.owner {
			return ownerPub, nil
		}
		return nil, nil
	}
	f.paid()
	source := `{"tags": {"tag:prod": ["machine:prod"]}, "rules": [
		{"src": ["role:member"], "dst": ["tag:prod"], "allow": ["record"]},
		{"src": ["user:` + f.member + `@example.test"], "dst": ["machine:prod"], "allow": ["recording_view"]}]}`
	if err := f.policy(source); err != nil {
		t.Fatal(err)
	}
	k1, _ := newKey(t, f.team, 1, nil)
	k1.ResetPublicKey = random(t, 32) // a client cannot name the reset authority: the server pins the owner's
	if _, err := f.s.CreateKey(f.ctx, f.owner, f.team, recording.KeyCreate{Key: k1, Grants: []recording.Grant{f.grant(f.member)}}); err != nil {
		t.Fatal(err)
	}
	pinned := f.machinePolicy(f.prod).Keys
	if len(pinned) != 1 || !bytes.Equal(pinned[0].ResetPublicKey, ownerPub) {
		t.Fatalf("generation 1 must pin the owner's writer key as the reset key: %+v", pinned)
	}
	now := time.Now().UTC()
	started := recording.Report{RecordingID: recID, TeamID: f.team, SessionID: "sess_1", Trigger: recording.TriggerRule, KeyGeneration: 1, Accounts: []string{f.member}, StartedAt: now}
	if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		return ApplyReportTx(ctx, tx, f.prod, recording.KindStarted, started)
	}); err != nil {
		t.Fatal(err)
	}
	reset := func(signer ed25519.PrivateKey) recording.Key {
		pub, _, _ := ed25519.GenerateKey(rand.Reader)
		k := recording.Key{Generation: 2, PublicKey: random(t, hybridkem.PublicKeySize), SigningPublicKey: pub, ResetPublicKey: ownerPub}
		k.ResetSignature = ed25519.Sign(signer, recording.ResetMessage(f.team, 2, k.PublicKey, k.SigningPublicKey, k.ResetPublicKey))
		return k
	}
	request := func(k recording.Key) recording.KeyCreate {
		return recording.KeyCreate{Key: k, Grants: []recording.Grant{f.grant(f.member)}}
	}
	if _, err := f.s.CreateKey(f.ctx, f.admin, f.team, request(reset(owner))); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an admin's reset = %v", err)
	}
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := f.s.CreateKey(f.ctx, f.owner, f.team, request(reset(other))); !errors.Is(err, ErrKeyConflict) {
		t.Fatalf("a reset signed by another key = %v", err)
	}
	withPrevious := request(reset(owner))
	withPrevious.SealedPrevious = sealed("a previous bundle nobody can open")
	if _, err := f.s.CreateKey(f.ctx, f.owner, f.team, withPrevious); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a reset that carries a previous bundle = %v", err)
	}
	if _, err := f.s.CreateKey(f.ctx, f.owner, f.team, request(reset(owner))); err != nil {
		t.Fatal(err)
	}
	keys := f.machinePolicy(f.prod).Keys
	if len(keys) != 2 || !recording.VerifyLink(f.team, keys[0], keys[1]) || recording.VerifyRotation(f.team, keys[0], keys[1]) {
		t.Fatalf("a machine must follow the reset as a reset: %+v", keys)
	}
	// Nobody can open the recording made under generation 1: there is no chain link to it.
	if _, err := f.s.Replay(f.ctx, f.member, recID, f.native()); !errors.Is(err, ErrKeyUnavailable) {
		t.Fatalf("replay of a recording made before the reset = %v, want ErrKeyUnavailable", err)
	}
	var audited int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.audit_events WHERE event_type='recording.key_reset'`).Scan(&audited); err != nil || audited < 1 {
		t.Fatalf("the reset must be audited: %d %v", audited, err)
	}
}

// Generation 1 is made by whichever browser starts the first recording: two at once must leave exactly one key, and
// the other is refused with ErrKeyConflict so it goes on with the winner's.
func TestPostgresFirstRecordingKeyRaceKeepsOneGenerationOne(t *testing.T) {
	f := newFixture(t)
	f.paid()
	if err := f.policy(`{"rules": [{"src": ["user:` + f.member + `@example.test"], "dst": ["machine:prod"], "allow": ["recording_view"]}]}`); err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 2)
	for _, account := range []string{f.owner, f.admin} {
		k, _ := newKey(t, f.team, 1, nil)
		go func() {
			_, err := f.s.CreateKey(f.ctx, account, f.team, recording.KeyCreate{Key: k, Grants: []recording.Grant{f.grant(f.member)}})
			errs <- err
		}()
	}
	var won, lost int
	for range 2 {
		switch err := <-errs; {
		case err == nil:
			won++
		case errors.Is(err, ErrKeyConflict):
			lost++
		default:
			t.Fatalf("CreateKey = %v", err)
		}
	}
	if won != 1 || lost != 1 {
		t.Fatalf("won %d, lost %d; want exactly one generation 1", won, lost)
	}
	if p := f.machinePolicy(f.prod); len(p.Keys) != 1 || p.Keys[0].Generation != 1 {
		t.Fatalf("keys after the race = %+v", p.Keys)
	}
}
