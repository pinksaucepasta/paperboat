package tunnelv1

import (
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/accessrights"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// teamMachine is a machine a team owns: enroller added it, boss owns the team, member and other are in it, stranger is in
// another team. Nobody has a grant yet.
type teamMachine struct {
	*tunnelPostgresFixture
	t                                       *testing.T
	service                                 *Service
	team, host                              string
	boss, enroller, member, other, stranger string
}

func newTeamMachine(t *testing.T) *teamMachine {
	f := &teamMachine{tunnelPostgresFixture: newTunnelPostgresFixture(t), t: t}
	f.boss, _ = f.addAccount(t, "tm-boss")
	f.enroller, f.host = f.addAccount(t, "tm-enroller")
	f.member, _ = f.addAccount(t, "tm-member")
	f.other, _ = f.addAccount(t, "tm-other")
	f.stranger, _ = f.addAccount(t, "tm-stranger")
	slug := strings.ReplaceAll(f.suffix, "_", "-")
	f.team = "tm-" + slug
	elsewhere := "tm-else-" + slug
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM paperboat.managed_hostnames WHERE resource_id IN (SELECT id FROM paperboat.tunnels WHERE created_by_host_id=$1)`,
			`DELETE FROM paperboat.tunnels WHERE created_by_host_id=$1`,
			`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`,
		} {
			f.exec(q, f.host)
		}
		f.exec(`DELETE FROM paperboat.billing_workspaces WHERE team_id=ANY($1::text[])`, []string{f.team, elsewhere})
		f.exec(`DELETE FROM paperboat.teams WHERE team_id=ANY($1::text[])`, []string{f.team, elsewhere})
	})
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$3,1),($2,$4,1)`, f.team, elsewhere, f.boss, f.stranger)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$3,1,'admin',true),($1,$4,1,'member',true),($1,$5,1,'member',true),($1,$6,1,'member',true),($2,$7,1,'admin',true)`,
		f.team, elsewhere, f.boss, f.enroller, f.member, f.other, f.stranger)
	f.exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) SELECT 'team:'||t,t,'active','team-pro',5,now()-interval '1 hour',now()+interval '1 hour' FROM unnest($1::text[]) t`, []string{f.team, elsewhere})
	f.exec(`UPDATE paperboat.user_machines SET online=true,owner_team_id=$2 WHERE id=$1`, f.host, f.team)
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3) ON CONFLICT DO NOTHING`, f.team, f.host, f.enroller)
	builder, err := NewEndpointBuilder("https://tunnels.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if f.service, err = NewService(f.repository, Config{EndpointBuilder: builder, CursorKey: []byte(strings.Repeat("k", 32))}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *teamMachine) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.database.SQL().ExecContext(context.Background(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *teamMachine) grant(account string, capabilities ...string) {
	f.t.Helper()
	teamstest.SetMachineAccess(f.t, f.database, f.team, f.host, account, capabilities...)
}

// deny adds a rule on every machine; subject is an account, or "" for everyone. The next grant writes the policy anew.
func (f *teamMachine) deny(subject, action string) {
	f.t.Helper()
	kind := "account"
	if subject == "" {
		kind = "all"
	}
	f.denyKind(kind, subject, action)
}

func (f *teamMachine) denyKind(kind, subject, action string) {
	f.t.Helper()
	f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT id,900,true,$2,$3,'all_machines','',$4,int4range(1,65535,'[]') FROM paperboat.workspace_policies WHERE team_id=$1`, f.team, kind, subject, action)
}

func (f *teamMachine) undeny() {
	f.t.Helper()
	f.exec(`DELETE FROM paperboat.workspace_policy_rules WHERE rule=900 AND policy_id IN (SELECT id FROM paperboat.workspace_policies WHERE team_id=$1)`, f.team)
}

func (f *teamMachine) selected() context.Context {
	return workspace.WithContext(context.Background(), workspace.Scope{ID: f.team, TeamID: f.team})
}

// signed is a request the machine signed, made for actor: a person who asked it, or the machine itself.
func (f *teamMachine) signed(actor string) tunnelapi.RequestContext {
	return tunnelapi.RequestContext{Actor: tunnelapi.Actor{AccountID: f.enroller, ActorID: actor, MachineID: f.host, HostID: f.host, HostTeamID: f.team, Role: "user", Scopes: []string{"tunnels:write"}}}
}

// person is a signed-in person's own request, from the console or pb.
func (f *teamMachine) person(account string) tunnelapi.RequestContext {
	return tunnelapi.RequestContext{Actor: tunnelapi.Actor{AccountID: account, ActorID: account, Role: "user", Scopes: []string{"tunnels:read", "tunnels:write"}}}
}

func (f *teamMachine) key(what string, generation int64) MutationInput {
	key := what + "-" + f.suffix
	return MutationInput{ExpectedGeneration: generation, IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key))}
}

func (f *teamMachine) create(actor, name, access string) (TunnelView, error) {
	result, err := f.service.CreateTunnel(f.selected(), f.signed(actor), CreateTunnelRequest{Name: name, AccessMode: access, Origin: OriginRequest{Scheme: "http", Address: "127.0.0.1:3000"}, MutationInput: f.key("create-"+name, 0)})
	return result.Tunnel, err
}

func (f *teamMachine) mustCreate(actor, name, access string) TunnelView {
	f.t.Helper()
	view, err := f.create(actor, name, access)
	if err != nil {
		f.t.Fatalf("%s by %s: %v", name, actor, err)
	}
	return view
}

func (f *teamMachine) lease(actor, id, access string) (tunnelstore.TunnelLeaseRecord, error) {
	f.t.Helper()
	store, err := tunnelstore.New(f.database)
	if err != nil {
		f.t.Fatal(err)
	}
	id += "-" + f.suffix
	hash := sha256.Sum256([]byte(id))
	now := time.Now().UTC().Truncate(time.Microsecond)
	result, err := store.CreateTunnelLeaseV1(f.selected(), tunnelstore.CreateTunnelLeaseV1Input{OperationID: "op-" + id, LeaseID: id, AuditEventID: "audit-" + id, AccountID: f.enroller, ActorID: actor, OnTeamHost: true, ActorType: "user",
		OwnerMachineID: f.host, OwnerSessionID: "session-" + id, OwnerSessionKind: "foreground", TargetScheme: "http", TargetAddress: "127.0.0.1:3000", AccessMode: access, Endpoint: "https://" + testutil.EndpointLabel(id) + ".tunnel.example.test",
		LeaseDeadline: now.Add(time.Minute), RequestHash: hash[:], IdempotencyKey: id, CorrelationID: id, RequestID: id, SourceMachineID: f.host, Now: now})
	return result.Lease, err
}

// stands is what the edge and the workers ask of a running tunnel.
func (f *teamMachine) stands(what, tunnel string, want bool) {
	f.t.Helper()
	var got bool
	if err := f.database.SQL().QueryRowContext(context.Background(), `SELECT paperboat.workspace_tunnel_stands(account_id,owner_team_id,id) FROM paperboat.tunnels WHERE id=$1`, tunnel).Scan(&got); err != nil || got != want {
		f.t.Errorf("%s: goes on = %v, %v, want %v", what, got, err, want)
	}
}

func (f *teamMachine) leave(account string) {
	f.t.Helper()
	if err := f.database.InTx(context.Background(), func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil {
			return err
		}
		return teams.RemoveMemberTx(ctx, tx, f.team, account)
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *teamMachine) generation(tunnel string) (generation int64) {
	f.t.Helper()
	if err := f.database.SQL().QueryRowContext(context.Background(), `SELECT generation FROM paperboat.tunnels WHERE id=$1`, tunnel).Scan(&generation); err != nil {
		f.t.Fatal(err)
	}
	return generation
}

func (f *teamMachine) open(account, tunnel, access, key string) error {
	f.t.Helper()
	_, err := f.service.PatchTunnel(f.selected(), f.person(account), tunnel, PatchTunnelRequest{AccessMode: &access, MutationInput: f.key(key, f.generation(tunnel))})
	return err
}

func (f *teamMachine) refused(what string, err error) {
	f.t.Helper()
	if !errors.Is(err, ErrHostNotFound) && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrMachinePublicationDenied) && !errors.Is(err, workspace.ErrForbidden) && !errors.Is(err, tunnelstore.ErrOwnerNotFound) && !errors.Is(err, tunnelstore.ErrLeasePublicationDenied) {
		f.t.Errorf("%s: %v, want a refusal", what, err)
	}
}

// Who the team's policy lets create tunnels on its machine does, public ones too; who added the machine has no say in it.
func TestWhoMakesTunnelsOnATeamsMachineOnPostgres(t *testing.T) {
	f := newTeamMachine(t)
	for name, actor := range map[string]string{"the enroller": f.enroller, "a member": f.member, "the machine": f.host, "another team's owner": f.stranger} {
		_, err := f.create(actor, "nobody-may", AccessPrivate)
		f.refused(name+" while no rule allows it", err)
	}
	f.grant(f.member, "tunnel_manage")
	for _, access := range []string{AccessPrivate, AccessTeam, AccessPublic} {
		view := f.mustCreate(f.member, "member-"+access, access)
		if view.OwnerTeamID != f.team || view.CreatedByActorID != f.member || view.AccessMode != access {
			t.Errorf("a member's %s tunnel = team %q, made by %q, %s", access, view.OwnerTeamID, view.CreatedByActorID, view.AccessMode)
		}
		f.stands("a member's "+access+" tunnel", view.ID, true)
	}
	for name, actor := range map[string]string{"the enroller": f.enroller, "another member": f.other, "another team's owner": f.stranger} {
		_, err := f.create(actor, "without-grant", AccessPrivate)
		f.refused(name+" without the grant", err)
		_, err = f.lease(actor, "without-grant-"+actor, "private")
		f.refused(name+"'s temporary tunnel without the grant", err)
	}
	lease, err := f.lease(f.member, "member-lease", "public")
	if err != nil || lease.OwnerTeamID.String != f.team || lease.ActorID != f.member {
		t.Fatalf("a member's temporary public tunnel = %+v, %v", lease, err)
	}
	mine := func(account string) (names []string) {
		t.Helper()
		page, err := f.service.ListTunnels(workspace.WithInventoryFilters(f.selected(), workspace.InventoryFilters{Owner: "mine"}), f.person(account), "", 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			names = append(names, item.Name)
		}
		return names
	}
	if got := mine(f.member); len(got) != 4 {
		t.Errorf("a member's own tunnels = %v", got)
	}
	f.grant(f.enroller, "tunnel_manage")
	if got := mine(f.enroller); len(got) != 0 {
		t.Errorf("the enroller is told these are theirs: %v", got)
	}
}

// One person added two of the team's machines: a request key used on one says nothing about a tunnel on the other.
func TestARequestKeyStaysWithItsMachineOnPostgres(t *testing.T) {
	f := newTeamMachine(t)
	f.grant("", "tunnel_manage")
	first := f.mustCreate(f.member, "same-key", AccessPrivate)
	if again := f.mustCreate(f.member, "same-key", AccessPrivate); again.ID != first.ID {
		t.Fatalf("repeated on its machine: %s, want %s", again.ID, first.ID)
	}
	lease, err := f.lease(f.member, "same-key-lease", "private")
	if err != nil {
		t.Fatal(err)
	}
	here, there := f.host, "mch_tm_second_"+f.suffix
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,configured_capabilities,owner_team_id,public_identity_key)
 VALUES($1,$2,$3,'linux','amd64','/workspace','online','occupied',true,ARRAY['tunnel_host'],$4,repeat('k',43))`, there, f.enroller, "env_"+there, f.team)
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3) ON CONFLICT DO NOTHING`, f.team, there, f.enroller)
	f.host = there
	f.grant("", "tunnel_manage")
	if view, err := f.create(f.member, "same-key", AccessPrivate); !errors.Is(err, ErrIdempotencyConflict) {
		t.Errorf("repeated on another machine: %+v, %v", view, err)
	}
	if other, err := f.lease(f.member, "same-key-lease", "private"); !errors.Is(err, tunnelstore.ErrIdempotencyConflict) {
		t.Errorf("a temporary tunnel (%s) repeated on another machine: %+v, %v", lease.ID, other, err)
	}
	f.exec(`DELETE FROM paperboat.team_resource_bindings WHERE resource_id=$1`, there)
	f.exec(`DELETE FROM paperboat.user_machines WHERE id=$1`, there)
	f.host = here
}

// Nobody signed in on the machine: it acts for its team, only as far as some member may, and its tunnels name it.
func TestATeamsMachineActsForItsTeamOnPostgres(t *testing.T) {
	f := newTeamMachine(t)
	f.grant(f.member, "tunnel_manage")
	view := f.mustCreate(f.host, "by-machine", AccessPublic)
	if view.CreatedByActorID != f.host || view.OwnerTeamID != f.team {
		t.Errorf("the machine's tunnel is made by %q of %q", view.CreatedByActorID, view.OwnerTeamID)
	}
	var kind, person, source string
	if err := f.database.SQL().QueryRowContext(context.Background(), `SELECT actor_type,coalesce(actor_user_id,''),coalesce(source_machine_id,'') FROM paperboat.audit_events WHERE resource_id=$1 ORDER BY cursor_sequence LIMIT 1`, view.ID).Scan(&kind, &person, &source); err != nil || kind != "host" || person != "" || source != f.host {
		t.Errorf("recorded as %q of person %q from %q, %v", kind, person, source, err)
	}
	f.deny(f.member, "public_tunnel")
	_, err := f.create(f.host, "no-member-may-public", AccessPublic)
	f.refused("the machine's public tunnel while no member may make one", err)
	f.mustCreate(f.host, "private-by-machine", AccessPrivate)
	f.stands("its public tunnel while no member may make one", view.ID, false)
	f.grant(f.other, "tunnel_manage")
	f.undeny()
	f.deny(f.member, "public_tunnel")
	f.mustCreate(f.host, "another-member-may-public", AccessPublic)
	f.stands("its public tunnel, denied to one member only", view.ID, true)
	f.deny("", "tunnel_manage")
	_, err = f.create(f.host, "denied-to-all", AccessPrivate)
	f.refused("the machine while a rule denies tunnels to everyone", err)
	f.stands("a running tunnel once tunnels are denied to everyone", view.ID, false)
}

// A rule against public tunnels: new ones, a private one made public, a paused one resumed, and those that already run.
func TestAPolicyForbidsPublicTunnelsOnPostgres(t *testing.T) {
	f := newTeamMachine(t)
	f.grant("", "tunnel_manage")
	public, private := f.mustCreate(f.member, "public", AccessPublic), f.mustCreate(f.member, "private", AccessPrivate)
	paused := f.mustCreate(f.member, "paused", AccessPublic)
	if _, err := f.service.PauseTunnel(f.selected(), f.person(f.member), paused.ID, f.key("pause", f.generation(paused.ID))); err != nil {
		t.Fatal(err)
	}
	f.deny(f.member, "public_tunnel")
	_, err := f.create(f.member, "public-2", AccessPublic)
	f.refused("a public tunnel", err)
	_, err = f.lease(f.member, "public-lease", "public")
	f.refused("a temporary public tunnel", err)
	f.refused("a private tunnel to anyone", f.open(f.member, private.ID, AccessPublic, "open-denied"))
	_, err = f.service.ResumeTunnel(f.selected(), f.person(f.member), paused.ID, f.key("resume-denied", f.generation(paused.ID)))
	f.refused("a paused public tunnel", err)
	if choices, err := f.repository.AccessChoices(f.selected(), f.member, private.ID); err != nil || slices.Contains(choices, AccessPublic) {
		t.Errorf("the page offers %v, %v", choices, err)
	}
	f.mustCreate(f.member, "still-private", AccessPrivate)
	f.stands("a public tunnel denied to its maker only", public.ID, true)
	if err := f.open(f.other, private.ID, AccessPublic, "open-other"); err != nil {
		t.Errorf("a colleague the rule does not name: %v", err)
	}
	f.deny("", "public_tunnel")
	f.stands("a public tunnel once those are denied to everyone", public.ID, false)
	f.undeny()
	f.stands("a public tunnel once the rule is gone", public.ID, true)
	f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT id,900,true,'role','member','machine',$2,'public_tunnel',int4range(1,65535,'[]') FROM paperboat.workspace_policies WHERE team_id=$1`, f.team, f.host)
	f.stands("a public tunnel denied to the role every member has", public.ID, false)
	f.stands("a private tunnel under that rule", f.mustCreate(f.member, "private-2", AccessPrivate).ID, true)
	// Nor does a terminal on the machine, where the machine makes it, get past a rule for everybody: on the machine or its tag.
	_, err = f.create(f.host, "from-a-terminal", AccessPublic)
	f.refused("a public tunnel from a terminal, denied to every member on the machine", err)
	f.undeny()
	f.exec(`INSERT INTO paperboat.workspace_policy_tags(policy_id,tag,machine_id) SELECT id,'prod',$2 FROM paperboat.workspace_policies WHERE team_id=$1`, f.team, f.host)
	f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT id,900,true,'all','','tag','prod','public_tunnel',int4range(1,65535,'[]') FROM paperboat.workspace_policies WHERE team_id=$1`, f.team)
	_, err = f.create(f.host, "from-a-terminal-by-tag", AccessPublic)
	f.refused("a public tunnel from a terminal, denied to everybody on the machine's tag", err)
	_, err = f.lease(f.host, "from-a-terminal-lease", "public")
	f.refused("a temporary one", err)
}

// The tunnel is the team's: it goes on without its maker and without whoever added the machine, colleagues and admins manage
// it, and it ends when the team has no plan, is suspended or no longer has the machine.
func TestATeamsTunnelOutlivesItsMakerOnPostgres(t *testing.T) {
	f := newTeamMachine(t)
	f.grant("", "tunnel_manage")
	tunnel := f.mustCreate(f.member, "outlives", AccessPublic)
	adders := f.mustCreate(f.enroller, "by-adder", AccessPrivate)
	temporary, err := f.lease(f.member, "outlives-lease", "private")
	if err != nil {
		t.Fatal(err)
	}
	for _, account := range []string{f.member, f.enroller} {
		f.leave(account)
		f.stands("the tunnel after "+account+" left", tunnel.ID, true)
		f.stands("the temporary tunnel after "+account+" left", temporary.ID, true)
		f.stands("the adder's tunnel after "+account+" left", adders.ID, true)
		if _, err := f.service.GetTunnel(f.selected(), f.person(account), tunnel.ID); err == nil {
			t.Errorf("%s still reads the team's tunnel", account)
		}
		_, err := f.service.DeleteTunnel(context.Background(), f.person(account), tunnel.ID, f.key("delete-"+account, f.generation(tunnel.ID)))
		f.refused(account+" ends the team's tunnel", err)
		_, err = f.create(account, "after-leaving", AccessPrivate)
		f.refused(account+" makes one after leaving", err)
	}
	if view, err := f.service.MakeLasting(f.selected(), f.person(f.other), temporary.ID, "kept", f.key("lasting", f.generation(temporary.ID))); err != nil || view.Tunnel.OwnerTeamID != f.team {
		t.Errorf("a colleague keeps the temporary tunnel: %+v, %v", view.Tunnel, err)
	}
	f.mustCreate(f.host, "machine-after-enroller", AccessPrivate)
	for what, change := range map[string][2]string{
		"without a plan":      {`UPDATE paperboat.billing_workspaces SET state='past_due' WHERE team_id=$1`, `UPDATE paperboat.billing_workspaces SET state='active' WHERE team_id=$1`},
		"of a suspended team": {`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=owner_account WHERE team_id=$1`, `UPDATE paperboat.teams SET suspended=false,suspended_at=NULL,suspended_by=NULL WHERE team_id=$1`},
	} {
		f.exec(change[0], f.team)
		f.stands("a tunnel "+what, tunnel.ID, false)
		f.exec(change[1], f.team)
		f.stands("a tunnel no longer "+what, tunnel.ID, true)
	}
	// The owner has no rule that lets them manage tunnels here, and still reads and ends any.
	f.grant("")
	f.refused("the owner opens it without the grant", f.open(f.boss, tunnel.ID, AccessPrivate, "boss-open"))
	if _, err := f.service.GetTunnel(f.selected(), f.person(f.boss), tunnel.ID); err != nil {
		t.Errorf("the owner reads it: %v", err)
	}
	_, err = f.service.DeleteTunnel(f.selected(), f.person(f.other), tunnel.ID, f.key("delete-other", f.generation(tunnel.ID)))
	f.refused("a member without the grant ends it", err)
	if _, err := f.service.DeleteTunnel(f.selected(), f.person(f.boss), tunnel.ID, f.key("delete-boss", f.generation(tunnel.ID))); err != nil {
		t.Errorf("the owner ends it: %v", err)
	}
	f.grant("", "tunnel_manage")
	_, err = f.service.ResumeTunnel(f.selected(), f.person(f.boss), tunnel.ID, f.key("resume-ended", f.generation(tunnel.ID)))
	if err == nil {
		t.Error("an ended tunnel came back")
	}
	left := f.mustCreate(f.other, "left-behind", AccessPrivate)
	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, f.host)
	f.stands("a tunnel on a machine that left the team", left.ID, false)
}

// A personal machine keeps its rules: its owner opens tunnels to anyone, somebody it is shared with does not, and a rule of the
// team the tunnel is for stops the public ones there too.
func TestPublicTunnelsOnAPersonalMachineOnPostgres(t *testing.T) {
	f := newTeamMachine(t)
	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, f.host)
	f.grant("", "tunnel_manage")
	personal := func(account, name, access string) (TunnelView, error) {
		request := f.person(account)
		request.Actor.MachineID, request.Actor.HostID = f.host, f.host
		result, err := f.service.CreateTunnel(f.selected(), request, CreateTunnelRequest{Name: name, AccessMode: access, Origin: OriginRequest{Scheme: "http", Address: "127.0.0.1:3000"}, MutationInput: f.key(name, 0)})
		return result.Tunnel, err
	}
	tunnel, err := personal(f.enroller, "owner-public", AccessPublic)
	if err != nil {
		t.Fatal(err)
	}
	f.stands("the owner's public tunnel", tunnel.ID, true)
	_, err = personal(f.member, "shared-public", AccessPublic)
	f.refused("a public tunnel on a colleague's machine", err)
	f.deny(f.enroller, "public_tunnel")
	f.stands("the owner's public tunnel under a rule against it", tunnel.ID, false)
	store, err := tunnelstore.New(f.database)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.VerifyTunnelLeaseRenewOwnerV1(f.selected(), f.enroller, f.host, AccessPublic); !errors.Is(err, tunnelstore.ErrLeasePublicationDenied) {
		t.Errorf("renewing a public tunnel under a rule against it: %v", err)
	}
	if _, err := store.VerifyTunnelLeaseRenewOwnerV1(f.selected(), f.enroller, f.host, AccessPrivate); err != nil {
		t.Errorf("renewing a private one: %v", err)
	}
	_, err = personal(f.enroller, "owner-public-2", AccessPublic)
	f.refused("the owner's public tunnel under a rule against it", err)
	if _, err = personal(f.enroller, "owner-private", AccessPrivate); err != nil {
		t.Errorf("the owner's private tunnel: %v", err)
	}
}

// The account of whoever added the machine ends or is banned: the team's tunnel and who may change it stay as they were.
func TestATeamsTunnelOutlivesTheAccountThatAddedItsMachineOnPostgres(t *testing.T) {
	f := newTeamMachine(t)
	f.grant("", "tunnel_manage")
	tunnel, own := f.mustCreate(f.member, "adder-gone", AccessPrivate), f.mustCreate(f.enroller, "made-by-adder", AccessPublic)
	t.Cleanup(func() { f.exec(`UPDATE paperboat.users SET status='active' WHERE id=$1`, f.enroller) })
	for _, status := range []string{"suspended", "deleted"} {
		f.exec(`UPDATE paperboat.users SET status=$2 WHERE id=$1`, f.enroller, status)
		f.stands("the tunnel, the adder "+status, tunnel.ID, true)
		f.stands("the adder's tunnel, the adder "+status, own.ID, true)
		right, err := accessrights.Of(context.Background(), f.database.Pool(), f.member, accessrights.Resource{Kind: "tunnel", ID: tunnel.ID, Owner: f.enroller, Machine: f.host, Action: "tunnel_manage"}, true)
		if err != nil || !right.Change {
			t.Errorf("the adder %s: a member may change who opens it: %+v, %v", status, right, err)
		}
		f.mustCreate(f.member, "after-"+status, AccessPublic)
	}
}

// A running tunnel and a new one follow one rule: allowed while an active member may make such a one there, however the rule
// names people.
func TestADenyForEverybodyStopsRunningTunnelsHoweverItIsWrittenOnPostgres(t *testing.T) {
	f := newTeamMachine(t)
	everybody := []string{f.boss, f.enroller, f.member, f.other}
	f.grant("", "tunnel_manage")
	tunnel := f.mustCreate(f.host, "denied", AccessPublic)
	for _, action := range []string{"tunnel_manage", "public_tunnel"} {
		check := func(what string, want bool) {
			t.Helper()
			f.stands(action+" denied to "+what, tunnel.ID, want)
			if _, err := f.create(f.host, strings.NewReplacer(" ", "-", "_", "-").Replace(action+" "+what), AccessPublic); (err == nil) != want {
				t.Errorf("%s denied to %s: a new one = %v, want allowed %v", action, what, err, want)
			}
			f.undeny()
		}
		f.deny(f.member, action)
		check("one person", true)
		for _, account := range everybody {
			f.deny(account, action)
		}
		check("every single person", false)
		for _, account := range everybody {
			f.exec(`INSERT INTO paperboat.workspace_policy_groups(policy_id,group_name,account_id) SELECT id,'everybody',$2 FROM paperboat.workspace_policies WHERE team_id=$1`, f.team, account)
		}
		f.denyKind("group", "everybody", action)
		check("a group of all", false)
		f.exec(`DELETE FROM paperboat.workspace_policy_groups WHERE group_name='everybody' AND policy_id IN (SELECT id FROM paperboat.workspace_policies WHERE team_id=$1)`, f.team)
	}
	// Only the owner, an admin, may make tunnels here: a rule against admins leaves nobody.
	f.grant("")
	f.grant(f.boss, "tunnel_manage")
	f.stands("a tunnel only the owner may make", tunnel.ID, true)
	f.denyKind("role", "admin", "tunnel_manage")
	f.stands("a tunnel denied to the last who might", tunnel.ID, false)
	f.undeny()

	temporary, err := f.lease(f.boss, "denied-lease", "private")
	if err != nil {
		t.Fatal(err)
	}
	f.grant("", "tunnel_manage")
	f.grant("") // saved: nobody may any more
	f.grant(f.boss)
	var ended bool
	if err := f.database.SQL().QueryRowContext(t.Context(), `SELECT end_reason IS NOT NULL FROM paperboat.tunnel_leases WHERE tunnel_id=$1`, temporary.ID).Scan(&ended); err != nil || !ended {
		t.Errorf("a temporary tunnel nobody may make ended = %v, %v", ended, err)
	}
}
