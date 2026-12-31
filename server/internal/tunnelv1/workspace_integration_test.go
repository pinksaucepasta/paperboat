package tunnelv1

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/accessrights"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// Exercises durable scope, authorization and replay against the production SQL.
// The fixture uses the existing isolated remote PostgreSQL opt-in boundary.
func TestPublisherWorkspaceOwnershipOnPostgres(t *testing.T) {
	f := newTRK07PostgresFixture(t)
	ctx := context.Background()
	owner, host := f.addAccount(t, "workspace-owner")
	member, _ := f.addAccount(t, "workspace-member")
	slugSuffix := strings.ReplaceAll(f.suffix, "_", "-")
	teamA, teamB := "ws-a-"+slugSuffix, "ws-b-"+slugSuffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.database.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	ids := []string{"workspace-pa-" + f.suffix, "workspace-pb-" + f.suffix, "workspace-personal-" + f.suffix}
	tunnelID := "workspace-tunnel-" + f.suffix
	t.Cleanup(func() {
		exec(`DELETE FROM paperboat.tunnels WHERE id=ANY($1::text[])`, append(ids, tunnelID))
		exec(`DELETE FROM paperboat.managed_hostnames WHERE resource_id=ANY($1::text[])`, append(ids, tunnelID))
		exec(`DELETE FROM paperboat.billing_workspaces WHERE team_id=ANY($1::text[])`, []string{teamA, teamB})
		exec(`DELETE FROM paperboat.teams WHERE team_id=ANY($1::text[])`, []string{teamA, teamB})
	})
	exec(`UPDATE paperboat.user_machines SET online=true WHERE id=$1`, host)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$3,1),($2,$3,1)`, teamA, teamB, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$3,1,'admin',true),($2,$3,1,'admin',true),($1,$4,1,'member',true),($2,$4,1,'member',true)`, teamA, teamB, owner, member)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$3,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour'),($2,$4,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour')`, "team:"+teamA, "team:"+teamB, teamA, teamB)
	selected := func(id string) context.Context {
		t.Helper()
		scope, err := workspace.Parse(id)
		if err != nil {
			t.Fatal(err)
		}
		return workspace.WithContext(ctx, scope)
	}
	ctxA, ctxB, personal := selected(teamA), selected(teamB), selected("personal")
	var initial CreateRecord
	for i, c := range []context.Context{ctxA, ctxB, personal} {
		id := ids[i]
		hash := sha256.Sum256([]byte(id))
		endpoint := testutil.EndpointID(id)
		input := CreateRecord{OperationID: "op-" + id, TunnelID: id, AccountID: owner, Name: "same-name", AccessMode: AccessPrivate, StableEndpointID: endpoint, StableEndpoint: "https://" + testutil.EndpointLabel(endpoint) + ".tunnels.example.test", HostID: host, ActorID: owner, AuditActorID: owner, ActorType: "host", AuditEventID: "audit-" + id, Origin: OriginRequest{Scheme: "http", Address: "127.0.0.1:3000"}, IdempotencyKey: id, RequestHash: hash, CorrelationID: id, RequestID: id}
		result, err := f.repository.Create(c, input)
		if err != nil {
			t.Fatal(err)
		}
		want := ""
		if i == 0 {
			want = teamA
			initial = input
		}
		if i == 1 {
			want = teamB
		}
		if result.Tunnel.OwnerTeamID.String != want || result.Tunnel.AccountID != owner {
			t.Fatalf("ownership=%+v", result.Tunnel)
		}
		var bindings, grants int
		if want != "" {
			if err := f.database.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.team_resource_bindings WHERE team_id=$1 AND resource_kind='tunnel' AND resource_id=$2`, want, id).Scan(&bindings); err != nil {
				t.Fatal(err)
			}
			if err := f.database.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.team_resource_grants WHERE team_id=$1 AND resource_id=$2 AND account_id=$3`, want, id, owner).Scan(&grants); err != nil {
				t.Fatal(err)
			}
			if bindings != 1 || grants != 2 {
				t.Fatalf("binding/grants=%d/%d", bindings, grants)
			}
		}
	}
	for i, c := range []context.Context{ctxA, ctxB, personal} {
		items, err := f.repository.List(c, owner, nil, 10)
		if err != nil || len(items.Rows) != 1 || items.Rows[0].ID != ids[i] {
			t.Fatalf("scope %d items=%+v err=%v", i, items, err)
		}
	}
	if _, err := f.repository.Get(ctxB, owner, ids[0]); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-workspace get: %v", err)
	}
	if _, err := f.repository.Create(ctxB, initial); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("cross-workspace replay: %v", err)
	}
	if _, _, err := f.repository.ResolveManagementAccount(ctxA, member, ids[0]); !errors.Is(err, ErrNotFound) {
		t.Fatalf("membership granted host execution: %v", err)
	}
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, teamA, host, owner)
	teamstest.SetMachineAccess(t, f.database, teamA, host, member, "tunnel_manage")
	request := tunnelapi.RequestContext{Actor: tunnelapi.Actor{AccountID: member, ActorID: member, Role: "user"}}
	scoped, mapped, _, err := scopeTunnelManagement(ctxA, f.repository, request, ids[0])
	if err != nil || mapped.Actor.AccountID != owner || mapped.Actor.ActorID != member {
		t.Fatalf("selected management %+v %v", mapped, err)
	}
	if _, _, err := f.repository.ResolveManagementAccount(ctxB, member, ids[1]); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other-team grant borrowed: %v", err)
	}
	teamstest.SetMachineAccess(t, f.database, teamA, host, member)
	if err := f.database.InTx(scoped, func(ctx context.Context, tx *db.Tx) error { return authorizeTunnelManagementTx(ctx, tx) }); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked resolved management: %v", err)
	}

	store, err := tunnelstore.New(f.database)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	hash := sha256.Sum256([]byte(tunnelID))
	leaseInput := tunnelstore.CreateTunnelLeaseV1Input{OperationID: "op-" + tunnelID, LeaseID: tunnelID, AuditEventID: "audit-" + tunnelID, AccountID: owner, ActorID: owner, ActorType: "host", OwnerMachineID: host, OwnerSessionID: "session-" + tunnelID, OwnerSessionKind: "foreground", TargetScheme: "http", TargetAddress: "127.0.0.1:3000", AccessMode: "private", Endpoint: "https://" + testutil.EndpointLabel(tunnelID) + ".tunnel.example.test", LeaseDeadline: now.Add(time.Minute), RequestHash: hash[:], IdempotencyKey: tunnelID, CorrelationID: tunnelID, RequestID: tunnelID, SourceMachineID: host, Now: now}

	// Unpaid admission must fail before operation, hostname, grants or resource
	// writes. Restore paid entitlement and reuse the exact request to prove no
	// idempotency slot was consumed by either rejected create.
	snapshotCounts := func() string {
		t.Helper()
		var counts string
		err := f.database.SQL().QueryRowContext(ctx, `SELECT jsonb_build_array(
   (SELECT count(*) FROM paperboat.operations),
   (SELECT count(*) FROM paperboat.audit_events),
   (SELECT count(*) FROM paperboat.tunnels),
   (SELECT count(*) FROM paperboat.tunnel_leases),
   (SELECT count(*) FROM paperboat.managed_hostnames),
   (SELECT count(*) FROM paperboat.team_resource_bindings),
   (SELECT count(*) FROM paperboat.team_resource_grants),
   (SELECT count(*) FROM paperboat.tunnel_routes),
   (SELECT count(*) FROM paperboat.tunnel_config_generations))::text`).Scan(&counts)
		if err != nil {
			t.Fatal(err)
		}
		return counts
	}
	before := snapshotCounts()
	exec(`UPDATE paperboat.billing_workspaces SET state='past_due' WHERE team_id=$1`, teamA)
	unpaidTunnel := initial
	unpaidTunnel.OperationID = "unpaid-" + initial.OperationID
	unpaidTunnel.TunnelID = "unpaid-" + initial.TunnelID
	unpaidTunnel.Name = "unpaid-name"
	unpaidTunnel.AuditEventID = "unpaid-" + initial.AuditEventID
	unpaidTunnel.IdempotencyKey = "unpaid-" + initial.IdempotencyKey
	unpaidTunnel.StableEndpointID = testutil.EndpointID(unpaidTunnel.TunnelID)
	unpaidTunnel.StableEndpoint = "https://" + testutil.EndpointLabel(unpaidTunnel.TunnelID) + ".tunnels.example.test"
	if _, err := f.repository.Create(ctxA, unpaidTunnel); !errors.Is(err, tunnelstore.ErrTeamSubscriptionRequired) {
		t.Fatalf("unpaid tunnel create: %v", err)
	}
	if _, err := store.CreateTunnelLeaseV1(ctxA, leaseInput); !errors.Is(err, tunnelstore.ErrTeamSubscriptionRequired) {
		t.Fatalf("unpaid tunnel create: %v", err)
	}
	if after := snapshotCounts(); before != after {
		t.Fatalf("denied publication persisted state: before=%s after=%s", before, after)
	}
	exec(`UPDATE paperboat.billing_workspaces SET state='active' WHERE team_id=$1`, teamA)
	if _, err := f.repository.Create(ctxA, unpaidTunnel); err != nil {
		t.Fatalf("paid tunnel recovery: %v", err)
	}
	ids = append(ids, unpaidTunnel.TunnelID)
	lease, err := store.CreateTunnelLeaseV1(ctxA, leaseInput)
	if err != nil {
		t.Fatal(err)
	}
	if lease.Lease.OwnerTeamID.String != teamA {
		t.Fatal("temporary tunnel workspace was not persisted")
	}
	if _, err := store.GetTunnelLeaseV1(ctxB, owner, tunnelID); !errors.Is(err, tunnelstore.ErrNotFound) {
		t.Fatalf("cross-workspace temporary tunnel get: %v", err)
	}
	exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, teamA, owner)
	if _, err := f.repository.Create(ctxA, initial); !errors.Is(err, workspace.ErrForbidden) {
		t.Fatalf("revoked creator replay: %v", err)
	}
	if _, err := store.StopTunnelLeaseV1(ctxA, tunnelstore.StopTunnelLeaseV1Input{ManagementAccountID: owner, OperationID: "stop-" + tunnelID, AuditEventID: "stop-audit-" + tunnelID, AccountID: owner, ActorID: owner, ActorType: "user", TunnelID: tunnelID, OwnerMachineID: host, OwnerSessionID: lease.Lease.OwnerSessionID, ExpectedGeneration: lease.Lease.Generation, RequestHash: hash[:], IdempotencyKey: "stop-" + tunnelID, CorrelationID: tunnelID, RequestID: tunnelID, Now: now}); !errors.Is(err, tunnelstore.ErrNotFound) {
		t.Fatalf("revoked temporary tunnel stop: %v", err)
	}
}

// X-21: `pb --workspace T tunnel create NAME --port P --team` on a machine in the team was refused invalid_request.
func TestTeamAccessTunnelCreateInTeamWorkspaceOnPostgres(t *testing.T) {
	f := newTRK07PostgresFixture(t)
	ctx := context.Background()
	owner, host := f.addAccount(t, "team-access-owner")
	team := "ws-t-" + strings.ReplaceAll(f.suffix, "_", "-")
	ids := []string{"workspace-team-http-" + f.suffix, "workspace-team-tcp-" + f.suffix}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.database.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		exec(`DELETE FROM paperboat.tunnels WHERE id=ANY($1::text[])`, ids)
		exec(`DELETE FROM paperboat.managed_hostnames WHERE resource_id=ANY($1::text[])`, ids)
		exec(`DELETE FROM paperboat.billing_workspaces WHERE team_id=$1`, team)
		exec(`DELETE FROM paperboat.teams WHERE team_id=$1`, team)
	})
	exec(`UPDATE paperboat.user_machines SET online=true WHERE id=$1`, host)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, owner)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour')`, "team:"+team, team)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, team, host, owner)
	scope, err := workspace.Parse(team)
	if err != nil {
		t.Fatal(err)
	}
	id := ids[0]
	hash := sha256.Sum256([]byte(id))
	endpoint := testutil.EndpointID(id)
	input := CreateRecord{OperationID: "op-" + id, TunnelID: id, AccountID: owner, Name: "team-access", AccessMode: AccessTeam, StableEndpointID: endpoint, StableEndpoint: "https://" + testutil.EndpointLabel(endpoint) + ".tunnels.example.test", HostID: host, ActorID: owner, AuditActorID: owner, ActorType: "host", AuditEventID: "audit-" + id, Origin: OriginRequest{Scheme: "http", Address: "127.0.0.1:3000"}, IdempotencyKey: id, RequestHash: hash, CorrelationID: id, RequestID: id}
	result, err := f.repository.Create(workspace.WithContext(ctx, scope), input)
	if err != nil {
		t.Fatalf("team-access tunnel create in the team workspace: %v", err)
	}
	if result.Tunnel.OwnerTeamID.String != team || result.Tunnel.AccessMode != AccessTeam {
		t.Fatalf("tunnel=%+v", result.Tunnel)
	}
	// The edge and native private access open TCP only for private tunnels: a team TCP tunnel is refused, never a public listener.
	tcp := input
	tcp.TunnelID, tcp.OperationID, tcp.IdempotencyKey, tcp.AuditEventID, tcp.Name = ids[1], "op-"+ids[1], ids[1], "audit-"+ids[1], "team-access-tcp"
	tcp.Origin = OriginRequest{Scheme: "tcp", Address: "127.0.0.1:5432"}
	if _, err := f.repository.Create(workspace.WithContext(ctx, scope), tcp); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("a team TCP tunnel was not refused: %v", err)
	}
}

// The page offers what the server takes. A team's tunnel says so and its maker can open it to the team, also on the team's
// machine, and there to anyone; a personal tunnel left on the machine stays private, and a teammate who manages one on another
// member's personal machine can only close it.
func TestTunnelSaysItsTeamAndWhoMayOpenItOnPostgres(t *testing.T) {
	f := newTRK07PostgresFixture(t)
	ctx := context.Background()
	owner, host := f.addAccount(t, "team-choice-owner")
	member, _ := f.addAccount(t, "team-choice-member")
	team := "ws-c-" + strings.ReplaceAll(f.suffix, "_", "-")
	ids := []string{"choice-team-" + f.suffix, "choice-personal-" + f.suffix, "choice-member-" + f.suffix}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.database.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		exec(`DELETE FROM paperboat.tunnels WHERE id=ANY($1::text[])`, ids)
		exec(`DELETE FROM paperboat.managed_hostnames WHERE resource_id=ANY($1::text[])`, ids)
		exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, host)
		exec(`DELETE FROM paperboat.billing_workspaces WHERE team_id=$1`, team)
		exec(`DELETE FROM paperboat.teams WHERE team_id=$1`, team)
	})
	exec(`UPDATE paperboat.user_machines SET online=true WHERE id=$1`, host)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, team, owner, member)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour')`, "team:"+team, team)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, team, host, owner)
	teamstest.SetMachineAccess(t, f.database, team, host, "", "tunnel_manage")
	scope, err := workspace.Parse(team)
	if err != nil {
		t.Fatal(err)
	}
	for id, maker := range map[string]string{ids[0]: owner, ids[2]: member} {
		endpoint := testutil.EndpointID(id)
		if _, err := f.repository.Create(workspace.WithContext(ctx, scope), CreateRecord{OperationID: "op-" + id, TunnelID: id, AccountID: maker, Name: strings.ReplaceAll(id, "_", "-"), AccessMode: AccessPrivate, StableEndpointID: endpoint, StableEndpoint: "https://" + testutil.EndpointLabel(endpoint) + ".tunnels.example.test",
			HostID: host, ActorID: maker, AuditActorID: maker, ActorType: "host", AuditEventID: "audit-" + id, Origin: OriginRequest{Scheme: "http", Address: "127.0.0.1:3000"}, IdempotencyKey: id, RequestHash: sha256.Sum256([]byte(id)), CorrelationID: id, RequestID: id}); err != nil {
			t.Fatal(err)
		}
	}
	f.createTunnel(t, owner, host, ids[1], "choice-personal")
	exec(`UPDATE paperboat.tunnels SET access_mode='private' WHERE id=$1`, ids[1])

	service, err := NewService(f.repository, Config{EndpointBuilder: func(string, string) (string, error) { return "", errors.New("a tunnel keeps its address") }, CursorKey: []byte(strings.Repeat("k", 32))})
	if err != nil {
		t.Fatal(err)
	}
	proof := "" // the machine that signed the request itself
	as := func(account, key string) tunnelapi.RequestContext {
		return tunnelapi.RequestContext{Actor: tunnelapi.Actor{AccountID: account, ActorID: account, HostID: proof, Role: "user", Scopes: []string{"tunnels:read", "tunnels:write"}}, RequestID: "req_" + key + f.suffix, CorrelationID: "corr_" + key + f.suffix}
	}
	reads := func(what, account, tunnel, ownerTeam, choices string) TunnelView {
		t.Helper()
		view, err := service.GetTunnel(ctx, as(account, "read"), tunnel)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if view.OwnerTeamID != ownerTeam || strings.Join(view.AccessChoices, " ") != choices {
			t.Errorf("%s: team %q, choices %v; want %q, %s", what, view.OwnerTeamID, view.AccessChoices, ownerTeam, choices)
		}
		return view
	}
	open := func(account, tunnel, mode, key string) error {
		t.Helper()
		var generation int64
		if err := f.database.SQL().QueryRowContext(ctx, `SELECT generation FROM paperboat.tunnels WHERE id=$1`, tunnel).Scan(&generation); err != nil {
			t.Fatal(err)
		}
		_, err := service.PatchTunnel(ctx, as(account, key), tunnel, PatchTunnelRequest{AccessMode: &mode, MutationInput: MutationInput{ExpectedGeneration: generation, IdempotencyKey: key + f.suffix, RequestHash: sha256.Sum256([]byte(key))}})
		return err
	}
	refused := func(what string, err, want error) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Errorf("%s = %v, want %v", what, err, want)
		}
	}
	reads("a team's tunnel on its maker's machine", owner, ids[0], team, "private people team public")
	reads("a personal tunnel", owner, ids[1], "", "private people public")
	refused("a personal tunnel to a team it is not in", open(owner, ids[1], AccessTeam, "no-team"), ErrTeamAccessWithoutTeam)
	reads("a teammate who manages the team's tunnel", member, ids[0], team, "private")
	refused("a teammate's change on another's personal machine", open(member, ids[0], AccessTeam, "personal-manager"), ErrMachinePublicationDenied)
	reads("its maker, on another member's personal machine", member, ids[2], team, "private people")
	refused("the maker's change on another member's personal machine", open(member, ids[2], AccessTeam, "personal-maker"), ErrMachinePublicationDenied)

	// No workspace is selected: its team still has to pay, and to know who changes it.
	exec(`UPDATE paperboat.billing_workspaces SET state='past_due' WHERE team_id=$1`, team)
	reads("a team that does not pay", owner, ids[0], team, "private people public")
	refused("a tunnel of a team that does not pay", open(owner, ids[0], AccessTeam, "unpaid"), tunnelstore.ErrTeamSubscriptionRequired)
	exec(`UPDATE paperboat.billing_workspaces SET state='active' WHERE team_id=$1`, team)
	exec(`UPDATE paperboat.teams SET owner_account=$2,sso_required=true,sso_session_seconds=3600 WHERE team_id=$1`, team, member)
	// The HTTP layer says 403 team_sso_required for it (ssoRefusal).
	_, readErr := service.GetTunnel(ctx, as(owner, "read"), ids[0])
	refused("reading a tunnel of a team whose single sign-on is due", readErr, ErrNotFound)
	refused("a tunnel of a team whose single sign-on is due", open(owner, ids[0], AccessTeam, "sso"), ErrNotFound)
	exec(`UPDATE paperboat.teams SET owner_account=$2,sso_required=false WHERE team_id=$1`, team, owner)

	exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, host, team)
	reads("a team's tunnel on the team's machine", owner, ids[0], team, "private people team public")
	reads("a manager who did not make it", member, ids[0], team, "private people team public")
	reads("a personal tunnel left on the team's machine", owner, ids[1], "", "private people")
	refused("a personal tunnel to the team", open(owner, ids[1], AccessTeam, "personal-team"), ErrTeamAccessWithoutTeam)

	person := ctx
	for name, token := range map[string]context.Context{"an API token": auth.WithAPIToken(person, "tok"), "a limited API token": auth.WithScopedToken(auth.WithAPIToken(person, "tok"), "tok")} {
		ctx = token
		reads(name, owner, ids[0], team, "private")
		refused(name, open(owner, ids[0], AccessTeam, "token"), ErrMachinePublicationDenied)
	}
	ctx, proof = person, host
	refused("the machine itself", open(owner, ids[0], AccessTeam, "machine"), ErrMachinePublicationDenied)
	proof = ""

	if err := open(member, ids[0], AccessTeam, "team-team"); err != nil {
		t.Fatalf("the team's tunnel to the team, by a manager who did not make it: %v", err)
	}
	if view := reads("after opening it to the team", owner, ids[0], team, "private people team public"); view.AccessMode != AccessTeam {
		t.Errorf("access = %q", view.AccessMode)
	}
	// Managing the machine's tunnels is the right; having made one is none.
	teamstest.SetMachineAccess(t, f.database, team, host, "")
	teamstest.SetMachineAccess(t, f.database, team, host, owner, "tunnel_manage")
	refused("the maker without the right to manage", open(member, ids[2], AccessTeam, "maker-lost"), ErrNotFound)
	if choices, err := f.repository.AccessChoices(ctx, member, ids[2]); err != nil || len(choices) != 0 {
		t.Errorf("the maker without the right is offered %v, %v", choices, err)
	}
	if choices, err := f.repository.AccessChoices(ctx, owner, "no-such-tunnel"); err != nil || len(choices) != 0 {
		t.Errorf("a tunnel that does not exist offers %v, %v", choices, err)
	}
	if right, err := accessrights.Of(ctx, f.database.Pool(), owner, accessrights.Resource{Kind: "tunnel", ID: ids[0], Owner: owner, Machine: "no-such-machine", Action: "tunnel_manage"}, true); !errors.Is(err, accessrights.ErrNoRight) || right != (accessrights.Right{}) {
		t.Errorf("a machine that does not exist gives %+v, %v", right, err)
	}
}

// A member's temporary tunnel on the team's machine is renewed by that machine after the member's SSO sign-in ran out;
// the member starts and stops none until they sign in again. The tunnel is the team's: it goes on when the member leaves.
func TestAMachineRenewsATeamsTunnelWithoutItsMakersSSOOnPostgres(t *testing.T) {
	f := newTRK07PostgresFixture(t)
	ctx := context.Background()
	owner, host := f.addAccount(t, "sso-renew-owner")
	member, _ := f.addAccount(t, "sso-renew-member")
	team, id := "ws-r-"+strings.ReplaceAll(f.suffix, "_", "-"), "sso-renew-"+f.suffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.database.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		exec(`DELETE FROM paperboat.tunnels WHERE id=$1`, id)
		exec(`DELETE FROM paperboat.managed_hostnames WHERE resource_id=$1`, id)
		exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, host)
		exec(`DELETE FROM paperboat.billing_workspaces WHERE team_id=$1`, team)
		exec(`DELETE FROM paperboat.teams WHERE team_id=$1`, team)
	})
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,sso_required,sso_session_seconds) VALUES($1,$2,1,true,3600)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active,sso_verified_at) VALUES($1,$2,1,'admin',true,NULL),($1,$3,1,'member',true,now())`, team, owner, member)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour')`, "team:"+team, team)
	exec(`UPDATE paperboat.user_machines SET online=true,owner_team_id=$2 WHERE id=$1`, host, team)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3) ON CONFLICT DO NOTHING`, team, host, owner)
	teamstest.SetMachineAccess(t, f.database, team, host, member, "tunnel_manage")
	teamstest.SetMachineAccess(t, f.database, team, host, owner, "tunnel_manage") // somebody is left who may, once the maker leaves
	scope, err := workspace.Parse(team)
	if err != nil {
		t.Fatal(err)
	}
	selected := workspace.WithContext(ctx, scope)
	store, err := tunnelstore.New(f.database)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	hash := sha256.Sum256([]byte(id))
	lease, err := store.CreateTunnelLeaseV1(selected, tunnelstore.CreateTunnelLeaseV1Input{OperationID: "op-" + id, LeaseID: id, AuditEventID: "audit-" + id, AccountID: owner, ActorID: member, OnTeamHost: true, ActorType: "user", OwnerMachineID: host, OwnerSessionID: "session-" + id, OwnerSessionKind: "foreground", TargetScheme: "http", TargetAddress: "127.0.0.1:3000", AccessMode: "private", Endpoint: "https://" + testutil.EndpointLabel(id) + ".tunnel.example.test", LeaseDeadline: now.Add(time.Minute), RequestHash: hash[:], IdempotencyKey: id, CorrelationID: id, RequestID: id, SourceMachineID: host, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	renew := func() error {
		_, err := store.RenewTunnelLeaseV1(selected, tunnelstore.RenewTunnelLeaseV1Input{AccountID: owner, ActorID: member, TunnelID: id, OwnerMachineID: host, OwnerSessionID: lease.Lease.OwnerSessionID, LeaseDeadline: now.Add(2 * time.Minute), Now: now})
		return err
	}
	stands := func(want bool) {
		t.Helper()
		if _, got, err := store.TunnelLeaseStandsV1(ctx, id, true); err != nil || got != want {
			t.Errorf("stands without the sign-in=%v, %v, want %v", got, err, want)
		}
	}
	stands(true) // the tunnel is the team's
	exec(`UPDATE paperboat.team_members SET sso_verified_at=now()-interval '2 hours' WHERE team_id=$1 AND account_id=$2`, team, member)
	if _, err := store.VerifyTunnelLeaseOwnerV1(selected, member, host, "private"); !errors.Is(err, tunnelstore.ErrOwnerNotFound) {
		t.Errorf("a new tunnel without the sign-in: %v", err)
	}
	stands(true)
	if err := renew(); err != nil {
		t.Errorf("renewal after the sign-in ran out: %v", err)
	}
	if _, err := store.StopTunnelLeaseV1(selected, tunnelstore.StopTunnelLeaseV1Input{ManagementAccountID: member, OperationID: "stop-" + id, AuditEventID: "stop-audit-" + id, AccountID: member, ActorID: member, ActorType: "user", TunnelID: id, OwnerMachineID: host, OwnerSessionID: lease.Lease.OwnerSessionID, ExpectedGeneration: lease.Lease.Generation, RequestHash: hash[:], IdempotencyKey: "stop-" + id, CorrelationID: id, RequestID: id, Now: now}); !errors.Is(err, workspace.ErrSSORequired) {
		t.Errorf("a person's stop without the sign-in: %v", err)
	}
	exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, team, member)
	stands(true)
	if err := renew(); err != nil {
		t.Errorf("renewal after its maker left the team: %v", err)
	}
	exec(`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=owner_account WHERE team_id=$1`, team)
	stands(false)
	if err := renew(); !errors.Is(err, tunnelstore.ErrNotFound) {
		t.Errorf("renewal for a suspended team: %v", err)
	}
}
