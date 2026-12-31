package inspectaccess

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/testutil"

	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// TestInspectorAuthorizationPostgres proves end-to-end inspector authorization
// with five real accounts against isolated PostgreSQL: owner (by ownership),
// explicitly authorized teammate (inspect+replay), view-only teammate (use
// grant: denied both), unrelated user (denied), and revoked member (denied
// after revocation). Denials mint nothing; inspect-only credentials cannot
// replay; single-grant removal preserves the other action; generation changes
// fence outstanding credentials; expiry and machine binding fail closed.
func TestInspectorAuthorizationPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() }) // the first cleanup runs last: later cleanups still use store
	if os.Getenv("PAPERBOAT_TEST_SCHEMA_READY") != "1" {
		if err = db.Migrate(ctx, store); err != nil {
			t.Fatal(err)
		}
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner := "usr_ia_owner_" + suffix
	mate := "usr_ia_mate_" + suffix
	viewer := "usr_ia_viewer_" + suffix
	stranger := "usr_ia_stranger_" + suffix
	exm := "usr_ia_ex_" + suffix
	team := "team_ia_" + suffix
	lease := "prv_ia_" + suffix
	session := "owner-session-ia-" + suffix
	machine := "mch_ia_" + suffix
	node := "edge-ia-" + suffix
	tunnel := "tun_ia_" + suffix
	route, leasedRoute := "rte_ia_"+suffix, testutil.LeasedTunnel{ID: lease}.Route()
	host := "00000000-0000-8000-8000-" + suffix[len(suffix)-12:] + ".tunnels.example.test"
	now := time.Now().UTC().Truncate(time.Microsecond)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := store.SQL().ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	credentialCount := func() int {
		t.Helper()
		var n int
		if e := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.inspector_credentials`).Scan(&n); e != nil {
			t.Fatal(e)
		}
		return n
	}
	t.Cleanup(func() {
		c := context.Background()
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.inspector_credentials WHERE account_id IN($1,$2,$3,$4,$5)`, owner, mate, viewer, stranger, exm)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.billing_workspaces WHERE team_id=$1`, team)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.teams WHERE team_id=$1`, team)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.tunnels WHERE id=$1`, lease)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.tunnels WHERE id=$1`, tunnel)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, node)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.control_environments WHERE id IN (SELECT environment_id FROM paperboat.user_machines WHERE id=$1)`, machine)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.user_machines WHERE id=$1`, machine)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.users WHERE id IN($1,$2,$3,$4,$5)`, owner, mate, viewer, stranger, exm)
	})
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@test.invalid','active'),($2,$2,$2||'@test.invalid','active'),($3,$3,$3||'@test.invalid','active'),($4,$4,$4||'@test.invalid','active'),($5,$5,$5||'@test.invalid','active')`, owner, mate, viewer, stranger, exm)
	key := sha256.Sum256([]byte("inspector-machine-key:" + suffix))
	publicKey := base64.RawURLEncoding.EncodeToString(key[:])
	exec(`INSERT INTO paperboat.user_machines  (id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,public_identity_key,installation_generation,worker_generation,worker_service_scope,connector_state) VALUES($1,$2,$3,'linux','amd64','/workspace','online','occupied',true,$4,1,1,'system','ready')`, machine, owner, "env_ia_"+suffix, publicKey)
	exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,endpoint_host,endpoint_tcp_port,endpoint_quic_port,carrier_endpoint_host,carrier_endpoint_tcp_port,carrier_endpoint_quic_port,carrier_server_spki_sha256,carrier_server_certificate_chain_pem,state,ready,capacity,last_heartbeat_at) VALUES($1,'test','1.0',$2,'edge.example.test',24001,24002,'edge.example.test',25001,25002,'sha256:'||repeat('b',64),'test-public-certificate-chain','ready',true,'{}',$3)`, node, "epoch-ia-"+suffix, now)
	testutil.LeasedTunnel{ID: lease, Host: "ia-" + suffix + ".tunnels.example.test", Account: owner, Machine: machine, Session: session, AccessMode: "team", Created: now, Ready: true}.Insert(t, store.SQL())
	testutil.ServedLease{Suffix: suffix, Tunnel: lease, Account: owner, Machine: machine, Node: node, Epoch: "epoch-ia-" + suffix, PublicKey: publicKey, RouteRevision: 7, Now: now}.Serve(t, exec)
	exec(`INSERT INTO paperboat.tunnels(id,account_id,name,desired_state,access_mode,generation,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,created_at,updated_at) VALUES($1,$2,$1,'active','team',3,$3,$4,$6,$2,$5,$5)`, tunnel, owner, "endpoint_00000000-0000-4000-8000-"+suffix[len(suffix)-12:], "https://"+host, now, machine)
	exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,origin_scheme,origin_address,generation,desired_state,created_by_actor_id,updated_by_actor_id,created_at,updated_at) VALUES($1,$2,'web','http','catch_all','http','127.0.0.1:3000',7,'active',$3,$3,$4,$4)`, route, tunnel, owner, now)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	// Team grants authorize only on a paid team.
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',3,$3,$4)`, "bw_"+team, team, now.Add(-time.Hour), now.Add(time.Hour))
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true),($1,$3,1,'member',true),($1,$4,1,'member',true),($1,$5,1,'member',true)`, team, owner, mate, viewer, exm)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation) VALUES($1,'tunnel',$2,$3,true,1),($1,'tunnel',$4,$3,true,1)`, team, lease, owner, tunnel)
	// The view-only teammate holds use grants: viewing must never imply
	// inspect or replay.
	exec(`INSERT INTO paperboat.team_resource_grants(team_id,account_id,resource_kind,resource_id,permission,generation,active) VALUES($1,$2,'tunnel',$3,'use',1,true),($1,$2,'tunnel',$4,'use',1,true)`, team, viewer, lease, tunnel)
	// One inspector grant travels the real teams issuance path (permission
	// validation, generation fencing, audit); the rest use direct fixtures.
	teamSvc := teams.NewService(store)
	var teamGen uint64
	if e := store.SQL().QueryRowContext(ctx, `SELECT generation FROM paperboat.teams WHERE team_id=$1`, team).Scan(&teamGen); e != nil {
		t.Fatal(e)
	}
	if _, err = teamSvc.Grant(ctx, owner, team, teams.GrantRequest{OperationID: "op_grant_ia_" + suffix, ExpectedGeneration: teamGen, AccountID: mate, ResourceKind: "tunnel", ResourceID: lease, Permission: "inspect", Active: true}); err != nil {
		t.Fatalf("teams grant inspect via API: %v", err)
	}
	teamstest.SetResourceAccess(t, store, team, mate, "tunnel", lease, "replay", true)
	teamstest.SetResourceAccess(t, store, team, mate, "tunnel", tunnel, "inspect", true)
	teamstest.SetResourceAccess(t, store, team, mate, "tunnel", tunnel, "replay", true)
	teamstest.SetResourceAccess(t, store, team, exm, "tunnel", lease, "inspect", true)

	svc := NewService(store)
	svc.now = func() time.Time { return now }
	// An API token or recipe pinned to another workspace finds no target, whoever its creator is.
	for _, c := range []struct {
		account, pin string
		found        bool
	}{{owner, "", true}, {owner, team, true}, {mate, team, true}, {mate, "", false}, {owner, "other-team", false}} {
		_, e := svc.Targets(workspace.WithPin(ctx, workspace.Scope{TeamID: c.pin}), c.account, tunnel, "inspect")
		if c.found && e != nil || !c.found && e != ErrNotAuthorized {
			t.Fatalf("targets of %s pinned to %q = %v", c.account, c.pin, e)
		}
	}
	issue := func(account, kind, id, route, action string) (IssueResult, error) {
		return svc.Issue(ctx, IssueRequest{AccountID: account, ResourceKind: kind, ResourceID: id, RouteID: route, Action: action, TTL: 5 * time.Minute})
	}
	authorize := func(machine, token, kind, id, route, action string) (Decision, error) {
		return svc.Authorize(ctx, AuthorizeRequest{MachineAccount: machine, Token: token, ResourceKind: kind, ResourceID: id, RouteID: route, Action: action})
	}

	// Owner holds both actions by ownership on both resources, with the route's
	// generation and a 10-second decision.
	ownerLeased, err := issue(owner, "tunnel", lease, leasedRoute, "inspect")
	if err != nil {
		t.Fatalf("owner issue inspect: %v", err)
	}
	inspectorOpens := func(account, tunnelID string) int {
		t.Helper()
		rows, err := store.SQL().QueryContext(ctx, `SELECT actor_type,coalesce(actor_user_id,''),result,resource_type,coalesce(metadata->>'action','')
 FROM paperboat.audit_events WHERE event_type='inspector.opened' AND actor_user_id=$1 AND resource_id=$2`, account, tunnelID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		count := 0
		for rows.Next() {
			var actorType, actorID, result, resourceType, action string
			if err := rows.Scan(&actorType, &actorID, &result, &resourceType, &action); err != nil {
				t.Fatal(err)
			}
			if actorType != "user" || actorID != account || result != "success" || resourceType != "tunnel" || action != "inspect" {
				t.Fatalf("inspector.opened = actor_type=%q actor_user_id=%q result=%q resource_type=%q action=%q", actorType, actorID, result, resourceType, action)
			}
			count++
		}
		if rows.Err() != nil {
			t.Fatal(rows.Err())
		}
		return count
	}
	if got := inspectorOpens(owner, lease); got != 1 {
		t.Fatalf("inspector.opened after first issue = %d, want 1", got)
	}
	ownerDecision, err := authorize(owner, ownerLeased.Token, "tunnel", lease, leasedRoute, "inspect")
	if err != nil {
		t.Fatalf("owner authorize: %v", err)
	}
	if ownerDecision.AccountID != owner || ownerDecision.OwnerAccountID != owner || ownerDecision.ResourceGeneration != 7 || ownerDecision.RouteGeneration != 7 || ownerDecision.TargetGeneration != 7 || ownerDecision.ExpiresAt.Sub(now) > 10*time.Second {
		t.Fatalf("owner decision=%+v", ownerDecision)
	}
	// Before readiness the inspector opens as soon as an edge serves the route, like the tunnel itself
	// (india/anvit 2026-12-17 02:40Z: readiness waits for every holder and the host's retry): issue, authorize and the
	// edge channel rest on the edge's own served report.
	exec(`UPDATE paperboat.tunnels SET summary_code='pending' WHERE id=$1`, lease)
	// ResolveAccess reads the node registry, so the node is a registered regional edge here.
	regional := `UPDATE paperboat.control_tunnel_nodes SET region='test-region',failure_domain='test-domain',roles=ARRAY['edge']::text[],transports=ARRAY['http3','http2']::text[],capacity_observed_at=$2,registry_expires_at=$3 WHERE id=$1`
	exec(regional, node, now, now.Add(time.Hour))
	early, err := issue(owner, "tunnel", lease, leasedRoute, "inspect")
	if err != nil {
		t.Fatalf("inspector before readiness: %v", err)
	}
	if _, err = authorize(owner, early.Token, "tunnel", lease, leasedRoute, "inspect"); err != nil {
		t.Fatalf("inspector authorize before readiness: %v", err)
	}
	// A second holder edge serves the route too: each edge's channel resolves to its own carrier (an unfiltered first row
	// was the other edge's, and that edge refused the inspector).
	node2, epoch2 := node+"-second", "epoch-ia2-"+suffix
	session2 := fmt.Sprintf("session_00000000-0000-4000-8000-%012d", (time.Now().UnixNano()+1)%1e12)
	exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,endpoint_host,endpoint_tcp_port,endpoint_quic_port,carrier_endpoint_host,carrier_endpoint_tcp_port,carrier_endpoint_quic_port,carrier_server_spki_sha256,carrier_server_certificate_chain_pem,state,ready,capacity,last_heartbeat_at) VALUES($1,'test','1.0',$2,'edge2.example.test',24001,24002,'edge2.example.test',25001,25002,'sha256:'||repeat('c',64),'test-public-certificate-chain','ready',true,'{}',$3)`, node2, epoch2, now)
	exec(regional, node2, now, now.Add(time.Hour))
	exec(`INSERT INTO paperboat.control_routes(id,environment_id,kind,public_host,target_host,target_port) SELECT $1,environment_id,'runtime_https_wss',$1||'.runtime.example.test','127.0.0.1',38080 FROM paperboat.user_machines WHERE id=$2`, "runtime2_"+suffix, machine)
	exec(`INSERT INTO paperboat.runtime_carrier_attachments(route_id,machine_id,account_id,installation_generation,worker_generation,process_id,generation,edge_node_id,edge_process_epoch,public_identity_key,route_revision,session_id,lease_session_id,admission,expires_at,active) SELECT $1,machine_id,account_id,installation_generation,worker_generation,process_id,generation,$2,$3,public_identity_key,route_revision,$4,$4,admission,expires_at,active FROM paperboat.runtime_carrier_attachments WHERE machine_id=$5 AND edge_node_id=$6`, "runtime2_"+suffix, node2, epoch2, session2, machine, node)
	exec(`INSERT INTO paperboat.endpoint_edge_assignments(route_id,endpoint_id,edge_node_id,edge_process_epoch,carrier_session_id,generation,observed_ready,observed_at) VALUES($6,$1,$2,$3,$4,1,true,$5)`, lease, node2, epoch2, session2, now, leasedRoute)
	for _, edge := range [][2]string{{node, "epoch-ia-" + suffix}, {node2, epoch2}} {
		access, err := svc.ResolveAccess(ctx, AccessRequest{AccountID: owner, Token: early.Token, ResourceKind: "tunnel", ResourceID: lease, RouteID: leasedRoute, Action: "inspect", Transport: "edge", EdgeNodeID: edge[0], EdgeProcessEpoch: edge[1]})
		if err != nil || access.Carrier.EdgeNodeID != edge[0] || access.Carrier.EdgeProcessEpoch != edge[1] {
			t.Fatalf("inspector edge channel on %s before readiness = %+v, %v", edge[0], access.Carrier, err)
		}
	}
	exec(`DELETE FROM paperboat.endpoint_edge_assignments WHERE route_id=$1 AND edge_node_id=$2`, lease, node2)
	exec(`DELETE FROM paperboat.control_routes WHERE id=$1`, "runtime2_"+suffix)
	exec(`DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, node2)
	if err = svc.RevokeCredential(ctx, owner, early.CredentialID); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE paperboat.tunnels SET summary_code='ready' WHERE id=$1`, lease)
	if _, err = issue(owner, "tunnel", tunnel, route, "replay"); err != nil {
		t.Fatalf("owner issue tunnel replay: %v", err)
	}

	// Console inspector channel (F17): a credential resolves only for its own
	// holder, to the machine that serves the tunnel.
	ownerBrowser, err := svc.ResolveBrowserCredential(ctx, owner, ownerLeased.CredentialID)
	if err != nil || ownerBrowser.MachineID != machine || ownerBrowser.WorkspaceID != "personal" || ownerBrowser.Action != "inspect" || ownerBrowser.ResourceGeneration != 7 || ownerBrowser.OwnerAccountID != owner {
		t.Fatalf("owner browser credential=%+v err=%v", ownerBrowser, err)
	}
	if _, err := svc.ResolveBrowserCredential(ctx, stranger, ownerLeased.CredentialID); err != ErrNotAuthorized {
		t.Fatalf("another user's credential resolved: %v", err)
	}
	ownerTunnel, err := issue(owner, "tunnel", tunnel, route, "inspect")
	if err != nil {
		t.Fatal(err)
	}
	// A rename moves the tunnel's generation only: an open inspector and the captures before it stay valid.
	exec(`UPDATE paperboat.tunnels SET name=name||'-renamed',generation=generation+1 WHERE id=$1`, tunnel)
	if d, err := authorize(owner, ownerTunnel.Token, "tunnel", tunnel, route, "inspect"); err != nil || d.ResourceGeneration != 7 || d.RouteGeneration != 7 {
		t.Fatalf("after a rename: %+v, %v", d, err)
	}
	if b, err := svc.ResolveBrowserCredential(ctx, owner, ownerTunnel.CredentialID); err != nil || b.MachineID != machine || b.WorkspaceID != "personal" || b.RouteID != route || b.ResourceGeneration != 7 {
		t.Fatalf("tunnel browser credential=%+v err=%v", b, err)
	}
	if _, err := svc.ResolveBrowserCredential(ctx, stranger, ownerTunnel.CredentialID); err != ErrNotAuthorized {
		t.Fatalf("another user's tunnel credential resolved: %v", err)
	}
	// A credential held through a team is of no use to an API token of another workspace.
	mateTunnel, err := issue(mate, "tunnel", tunnel, route, "inspect")
	if err != nil {
		t.Fatal(err)
	}
	for pin, want := range map[string]error{team: nil, "": ErrNotAuthorized, "other-team": ErrNotAuthorized} {
		pinned := workspace.WithPin(ctx, workspace.Scope{TeamID: pin})
		if _, err := svc.ResolveBrowserCredential(pinned, mate, mateTunnel.CredentialID); err != want {
			t.Fatalf("team credential resolved with a token of %q = %v", pin, err)
		}
		if _, err := svc.Authorize(pinned, AuthorizeRequest{MachineAccount: owner, Token: mateTunnel.Token, ResourceKind: "tunnel", ResourceID: tunnel, RouteID: route, Action: "inspect"}); err != want {
			t.Fatalf("team credential used with a token of %q = %v", pin, err)
		}
	}
	// Who holds it through a team needs that team's SSO sign-in, for a new one and to keep one open.
	exec(`UPDATE paperboat.teams SET sso_required=true,sso_session_seconds=3600 WHERE team_id=$1`, team)
	_, issued := issue(mate, "tunnel", tunnel, route, "inspect")
	_, opened := svc.ResolveBrowserCredential(ctx, mate, mateTunnel.CredentialID)
	_, used := authorize(owner, mateTunnel.Token, "tunnel", tunnel, route, "inspect")
	_, found := svc.Targets(ctx, mate, tunnel, "inspect")
	for what, err := range map[string]error{"issue": issued, "open": opened, "use": used, "targets": found} {
		if err != teams.ErrSSORequired {
			t.Errorf("%s with the SSO sign-in due: %v", what, err)
		}
	}
	if _, err := issue(owner, "tunnel", tunnel, route, "inspect"); err != nil {
		t.Errorf("the owner of the tunnel is asked for the team's SSO: %v", err)
	}
	exec(`UPDATE paperboat.team_members SET sso_verified_at=now() WHERE team_id=$1 AND account_id=$2`, team, mate)
	if _, err := issue(mate, "tunnel", tunnel, route, "inspect"); err != nil {
		t.Errorf("after the SSO sign-in: %v", err)
	}
	exec(`UPDATE paperboat.teams SET sso_required=false WHERE team_id=$1`, team)
	if renewed, err := svc.Renew(ctx, owner, ownerTunnel.CredentialID, 5*time.Minute); err != nil || renewed.Before(ownerTunnel.ExpiresAt) {
		t.Fatalf("tunnel renew=%v err=%v", renewed, err)
	}
	exec(`UPDATE paperboat.tunnels SET desired_state='paused' WHERE id=$1`, tunnel)
	if _, err := svc.ResolveBrowserCredential(ctx, owner, ownerTunnel.CredentialID); err != ErrNotAuthorized {
		t.Fatalf("a paused tunnel's credential opened a console inspector channel: %v", err)
	}
	exec(`UPDATE paperboat.tunnels SET desired_state='active' WHERE id=$1`, tunnel)

	// Renewal keeps an open channel's credential alive in place: same ID and token, later expiry; others and the dead are refused.
	opensBefore := inspectorOpens(owner, lease)
	renewable, err := issue(owner, "tunnel", lease, leasedRoute, "inspect")
	if err != nil {
		t.Fatal(err)
	}
	if got := inspectorOpens(owner, lease); got != opensBefore+1 {
		t.Fatalf("inspector.opened after issue = %d, want %d", got, opensBefore+1)
	}
	svc.now = func() time.Time { return now.Add(4 * time.Minute) }
	renewed, err := svc.Renew(ctx, owner, renewable.CredentialID, 5*time.Minute)
	if err != nil || !renewed.After(renewable.ExpiresAt) {
		t.Fatalf("renew=%v err=%v, original expiry %v", renewed, err, renewable.ExpiresAt)
	}
	if got := inspectorOpens(owner, lease); got != opensBefore+1 {
		t.Fatalf("renewal wrote inspector.opened: got %d, want %d", got, opensBefore+1)
	}
	if _, err = svc.Renew(ctx, stranger, renewable.CredentialID, 5*time.Minute); err != ErrNotAuthorized {
		t.Fatalf("another user renewed a credential: %v", err)
	}
	if _, err = svc.Renew(ctx, owner, renewable.CredentialID, time.Hour); err != ErrInvalid {
		t.Fatalf("renewal past the credential maximum accepted: %v", err)
	}
	svc.now = func() time.Time { return now.Add(6 * time.Minute) }
	if _, err = svc.ResolveBrowserCredential(ctx, owner, renewable.CredentialID); err != nil {
		t.Fatalf("renewed credential expired at its original expiry: %v", err)
	}
	if _, err = svc.Renew(ctx, owner, ownerLeased.CredentialID, 5*time.Minute); err != ErrNotAuthorized {
		t.Fatalf("an expired credential was renewed: %v", err)
	}
	svc.now = func() time.Time { return now }
	if err = svc.RevokeCredential(ctx, owner, renewable.CredentialID); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.Renew(ctx, owner, renewable.CredentialID, 5*time.Minute); err != ErrNotAuthorized {
		t.Fatalf("a revoked credential was renewed: %v", err)
	}

	// Authorized teammate holds both actions on both resources.
	mateLeasedReplay, err := issue(mate, "tunnel", lease, leasedRoute, "replay")
	if err != nil {
		t.Fatalf("mate issue replay: %v", err)
	}
	if _, err = authorize(owner, mateLeasedReplay.Token, "tunnel", lease, leasedRoute, "replay"); err != nil {
		t.Fatalf("mate authorize replay: %v", err)
	}
	if _, err = issue(mate, "tunnel", tunnel, route, "inspect"); err != nil {
		t.Fatalf("mate issue tunnel inspect: %v", err)
	}
	if mateBrowser, err := svc.ResolveBrowserCredential(ctx, mate, mateLeasedReplay.CredentialID); err != nil || mateBrowser.Action != "replay" || mateBrowser.MachineID != machine {
		t.Fatalf("granted teammate browser credential=%+v err=%v", mateBrowser, err)
	}

	// View-only teammate and unrelated user are denied without side effects.
	before := credentialCount()
	if _, err = issue(viewer, "tunnel", lease, leasedRoute, "inspect"); err == nil {
		t.Fatal("use-granted viewer issued inspect")
	}
	if _, err = issue(viewer, "tunnel", tunnel, route, "replay"); err == nil {
		t.Fatal("use-granted viewer issued replay")
	}
	if _, err = issue(stranger, "tunnel", lease, leasedRoute, "inspect"); err == nil {
		t.Fatal("unrelated user issued inspect")
	}
	if _, err = authorize(owner, "iat_forged", "tunnel", lease, leasedRoute, "inspect"); err == nil {
		t.Fatal("forged token authorized")
	}
	if got := credentialCount(); got != before {
		t.Fatalf("denials minted credentials: before=%d after=%d", before, got)
	}

	// Wrong selectors, wrong action and foreign machine account fail closed.
	if _, err = authorize(owner, mateLeasedReplay.Token, "tunnel", lease, leasedRoute, "inspect"); err == nil {
		t.Fatal("replay credential authorized for inspect")
	}
	if _, err = authorize(owner, mateLeasedReplay.Token, "tunnel", tunnel, route, "replay"); err == nil {
		t.Fatal("one tunnel's credential authorized for another")
	}
	if _, err = authorize(stranger, mateLeasedReplay.Token, "tunnel", lease, leasedRoute, "replay"); err == nil {
		t.Fatal("foreign machine account authorized")
	}

	// Removing one grant preserves the other action: revoke mate's temporary tunnel
	// replay grant only. Outstanding replay credentials die immediately while
	// inspect (and the tunnel replay grant) keep working.
	teamstest.SetResourceAccess(t, store, team, mate, "tunnel", lease, "replay", false)
	if _, err = authorize(owner, mateLeasedReplay.Token, "tunnel", lease, leasedRoute, "replay"); err == nil {
		t.Fatal("revoked replay credential still authorized")
	}
	if _, err = issue(mate, "tunnel", lease, leasedRoute, "replay"); err == nil {
		t.Fatal("revoked replay re-issued")
	}
	mateLeasedInspect, err := issue(mate, "tunnel", lease, leasedRoute, "inspect")
	if err != nil {
		t.Fatalf("mate inspect after replay revocation: %v", err)
	}
	if _, err = authorize(owner, mateLeasedInspect.Token, "tunnel", lease, leasedRoute, "inspect"); err != nil {
		t.Fatalf("mate inspect after replay revocation: %v", err)
	}

	// Inspect-only cannot replay: the ex-member path first proves a teammate
	// with only inspect is denied replay issuance.
	exmInspect, err := issue(exm, "tunnel", lease, leasedRoute, "inspect")
	if err != nil {
		t.Fatalf("exmember issue inspect: %v", err)
	}
	if _, err = issue(exm, "tunnel", lease, leasedRoute, "replay"); err == nil {
		t.Fatal("inspect-only member issued replay")
	}
	_ = exmInspect

	// Revoked member loses everything immediately: deactivate membership.
	exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, team, exm)
	if _, err = authorize(owner, exmInspect.Token, "tunnel", lease, leasedRoute, "inspect"); err == nil {
		t.Fatal("removed member credential still authorized")
	}
	if _, err = issue(exm, "tunnel", lease, leasedRoute, "inspect"); err == nil {
		t.Fatal("removed member re-issued")
	}

	// Generation fencing is real: bumping the tunnel route generation denies
	// outstanding credentials; fresh issuance picks up the new triple.
	mateTunnelReplay, err := issue(mate, "tunnel", tunnel, route, "replay")
	if err != nil {
		t.Fatalf("mate tunnel replay issue: %v", err)
	}
	exec(`UPDATE paperboat.tunnel_routes SET generation=generation+1 WHERE id=$1`, route)
	if _, err = authorize(owner, mateTunnelReplay.Token, "tunnel", tunnel, route, "replay"); err == nil {
		t.Fatal("stale-generation credential authorized")
	}
	fresh, err := issue(mate, "tunnel", tunnel, route, "replay")
	if err != nil {
		t.Fatalf("re-issue after generation change: %v", err)
	}
	decision, err := authorize(owner, fresh.Token, "tunnel", tunnel, route, "replay")
	if err != nil || decision.RouteGeneration != 8 {
		t.Fatalf("fresh decision=%+v err=%v", decision, err)
	}

	// Expiry fails closed, and credential revocation is holder/owner-only.
	svc.now = func() time.Time { return now.Add(6 * time.Minute) }
	if _, err = authorize(owner, fresh.Token, "tunnel", tunnel, route, "replay"); err == nil {
		t.Fatal("expired credential authorized")
	}
	svc.now = func() time.Time { return now }
	if err = svc.RevokeCredential(ctx, stranger, fresh.CredentialID); err == nil {
		t.Fatal("unrelated user revoked a credential")
	}
	if err = svc.RevokeCredential(ctx, mate, fresh.CredentialID); err != nil {
		t.Fatalf("holder revoke: %v", err)
	}
	if _, err = authorize(owner, fresh.Token, "tunnel", tunnel, route, "replay"); err == nil {
		t.Fatal("revoked credential authorized")
	}
	if _, err = svc.Cleanup(ctx, 100000); err == nil {
		t.Fatal("oversized cleanup accepted")
	}
}
