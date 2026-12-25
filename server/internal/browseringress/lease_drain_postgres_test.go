package browseringress

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	wire "github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/browseraccess"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/ingressprojection"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

type leaseFixture struct {
	ctx         context.Context
	store       *db.DB
	owner       string
	lease, host string
	node, epoch string
	now         time.Time
	exec        func(q string, args ...any)
}

// newLeaseFixture serves one running temporary tunnel of mode on a ready edge, with no browser viewer policy.
func newLeaseFixture(t *testing.T, mode string) leaseFixture {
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
	t.Cleanup(func() { store.Close() })
	if os.Getenv("PAPERBOAT_TEST_SCHEMA_READY") != "1" {
		if err = db.Migrate(ctx, store); err != nil {
			t.Fatal(err)
		}
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, lease := "usr_bi_"+suffix, "tun_bi_"+suffix
	machine, node, epoch, host := "mch_bi_"+suffix, "edge-bi-"+suffix, "epoch-bi-"+suffix, "pv-"+suffix+".tunnel.example.test"
	now := time.Now().UTC().Truncate(time.Microsecond)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := store.SQL().ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	t.Cleanup(func() {
		c := context.Background()
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.tunnels WHERE id=$1`, lease)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, node)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.control_environments WHERE id IN (SELECT environment_id FROM paperboat.user_machines WHERE id=$1)`, machine)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.user_machines WHERE id=$1`, machine)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.users WHERE id=$1`, owner)
	})
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@test.invalid','active')`, owner)
	key := sha256.Sum256([]byte("browseringress-machine-key:" + suffix))
	publicKey := base64.RawURLEncoding.EncodeToString(key[:])
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,public_identity_key,installation_generation,worker_generation,worker_service_scope,connector_state) VALUES($1,$2,$3,'linux','amd64','/workspace','online','occupied',true,$4,1,1,'system','ready')`, machine, owner, "env_bi_"+suffix, publicKey)
	exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,endpoint_host,endpoint_tcp_port,endpoint_quic_port,carrier_endpoint_host,carrier_endpoint_tcp_port,carrier_endpoint_quic_port,carrier_server_spki_sha256,carrier_server_certificate_chain_pem,state,ready,capacity,last_heartbeat_at,roles,transports,registry_expires_at,region,failure_domain,capacity_observed_at) VALUES($1,'test','1.0',$2,'edge.example.test',24001,24002,'edge.example.test',25001,25002,'sha256:'||repeat('b',64),'test-public-certificate-chain','ready',true,'{}',$3,'{edge}','{http2,http3}',$3::timestamptz+interval '1 hour','test-region','test-domain',$3)`, node, epoch, now)
	// The edge's decision needs the machine's environment to be its own workspace.
	exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id,desired_state) VALUES($1,$2,$3,'active')`, "env_bi_"+suffix, machine, owner)
	testutil.LeasedTunnel{ID: lease, Host: host, Account: owner, Machine: machine, Session: "owner-session-bi-" + suffix, AccessMode: mode, Created: now, Ready: true}.Insert(t, store.SQL())
	testutil.ServedLease{Suffix: suffix, Tunnel: lease, Account: owner, Machine: machine, Node: node, Epoch: epoch, PublicKey: publicKey, RouteRevision: 7, Now: now}.Serve(t, exec)
	exec(`INSERT INTO paperboat.machine_control_renewals(operation_id,machine_id,installation_generation,credential_jti,issued_at,expires_at,session_generation) VALUES($1,$2,1,$3,$4,$5,1)`, "mc_bi_"+suffix, machine, "mcc_bi_"+suffix, now, now.Add(time.Hour))
	exec(`INSERT INTO paperboat.machine_control_sessions(machine_id,installation_generation,session_generation,operation_id,credential_jti,issued_at,expires_at) VALUES($1,1,1,$2,$3,$4,$5)`, machine, "mc_bi_"+suffix, "mcc_bi_"+suffix, now, now.Add(time.Hour))
	return leaseFixture{ctx: ctx, store: store, owner: owner, lease: lease, host: host, node: node, epoch: epoch, now: now, exec: exec}
}

type openQuota struct{}

func (openQuota) CheckWorkspaceBandwidthTx(context.Context, *db.Tx, string, time.Time) (bool, error) {
	return true, nil
}

func (f leaseFixture) route() string { return testutil.LeasedTunnel{ID: f.lease}.Route() }

// serves reports whether the edge gets its decision for a viewer who signed in to a tunnel of mode.
func (f leaseFixture) serves(t *testing.T, mode string) bool {
	t.Helper()
	now := time.Now().UTC()
	d, err := (&Service{DB: f.store, Quota: openQuota{}}).Resolve(f.ctx, browseraccess.Authorization{AccountID: f.owner, OwnerAccountID: f.owner, ResourceKind: "tunnel", ResourceID: f.lease,
		RouteID: f.route(), ResourceGeneration: 1, RouteGeneration: 7, ViewerPolicyGeneration: 1, Hostname: f.host, AccessMode: mode, GrantID: "grant_" + f.lease, GrantGeneration: 1, MembershipGeneration: 1,
		IssuedAt: now, ExpiresAt: now.Add(10 * time.Second)}, f.node, f.epoch)
	if err != nil {
		t.Log(err)
	} else if d.Binding.Audience != mode || d.PrincipalID != f.owner || d.Binding.RouteID != f.route() {
		t.Fatalf("decision for a viewer of a %s tunnel = %+v", mode, d)
	}
	return err == nil
}

// F1 follow-up: a draining edge keeps its private/team temporary tunnel until the drain deadline.
func TestDrainingEdgeKeepsServingATemporaryTunnelUntilDeadlinePostgres(t *testing.T) {
	f := newLeaseFixture(t, "team")
	exec, node, now := f.exec, f.node, f.now
	serves := func() bool { return f.serves(t, "team") }
	if !serves() {
		t.Fatal("ready edge does not serve the tunnel: fixture is incomplete")
	}
	for _, grace := range []time.Duration{10 * time.Minute, 90 * time.Second} {
		exec(`UPDATE paperboat.control_tunnel_nodes SET state='draining',ready=false,drain_deadline=$2 WHERE id=$1`, node, now.Add(grace))
		if !serves() {
			t.Fatalf("draining edge (deadline in %s) dropped the tunnel before the deadline", grace)
		}
	}
	exec(`UPDATE paperboat.control_tunnel_nodes SET drain_deadline=$2 WHERE id=$1`, node, now.Add(-time.Second))
	if serves() {
		t.Fatal("drained edge kept the tunnel after the drain deadline")
	}
	exec(`UPDATE paperboat.control_tunnel_nodes SET state='ready',ready=true,drain_deadline=NULL WHERE id=$1`, node)
	if !serves() {
		t.Fatal("tunnel not restored after the edge returned to ready")
	}
}

// User decision 2026-12-22: a list on a public tunnel signs in its page loads only, on every plan: the edge gets the public
// decision, at the list's generation, and never one that asks everybody to sign in.
func TestListOnAPublicTemporaryTunnelServesPageLoadDecisionsOnlyPostgres(t *testing.T) {
	f := newLeaseFixture(t, "public")
	f.exec(`INSERT INTO paperboat.billing_workspaces(id,user_id,product_code,state,provider_subscription_id,period_start,period_end) VALUES('personal:'||$1,$1,'pro-monthly','active','sub_'||$1,now()-interval '1 day',now()+interval '1 day')`, f.owner)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.billing_workspaces WHERE id='personal:'||$1`, f.owner)
	})
	f.exec(`INSERT INTO paperboat.browser_viewer_policies(resource_kind,resource_id,owner_account_id,audience,allowed_emails,generation,updated_by_account,created_at,updated_at) VALUES('tunnel',$1,$2,'specific_emails','{guest@partner.test}',4,$2,$3,$3)`, f.lease, f.owner, f.now)
	decisions, err := ingressprojection.SQLIngressSource{DB: f.store, ReadOnly: true}.Edge(f.ctx, f.node, f.epoch)
	if err != nil {
		t.Fatal(err)
	}
	var found []wire.IngressDecision
	for _, d := range decisions {
		if d.Binding.Hostname == f.host {
			found = append(found, d)
		}
	}
	if len(found) != 1 || found[0].PolicyGeneration != 4 || found[0].Binding.Audience != "public" || found[0].Binding.RouteID != f.route() {
		t.Fatalf("page load decision = %+v; want the public one at the list's generation", found)
	}
	for _, mode := range []string{"private", "team"} {
		if f.serves(t, mode) {
			t.Fatalf("a public tunnel got a %s decision", mode)
		}
	}
}

// A browser viewer's decision on an edge rests on the route's assignment to that edge, not on the tunnel's readiness
// (its summary), which waits for every holder and the host's retry: india/anvit 2026-12-17 02:40Z served a new one
// ~6 s after us-west-1. Same rule as the public decision.
func TestTemporaryTunnelServedByThisEdgeBeforeReadinessPostgres(t *testing.T) {
	f := newLeaseFixture(t, "team")
	f.exec(`UPDATE paperboat.tunnels SET summary_code='pending' WHERE id=$1`, f.lease)
	if !f.serves(t, "team") {
		t.Fatal("the edge serving the tunnel got no decision before readiness")
	}
	// Only that edge: one the route is no longer assigned to has no decision.
	f.exec(`UPDATE paperboat.endpoint_edge_assignments SET desired='removed',observed_ready=false WHERE route_id=$1`, f.route())
	if f.serves(t, "team") {
		t.Fatal("an edge that does not serve the tunnel got a decision")
	}
}

// A team's public tunnel stays up when its maker's SSO sign-in in the team runs out; only the maker, who acts, is asked.
func TestATeamsPublicTunnelStaysUpWithoutItsMakersSSOPostgres(t *testing.T) {
	f := newLeaseFixture(t, "public")
	team, boss := "sso-"+strings.TrimPrefix(f.owner, "usr_bi_"), f.owner+"_boss"
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.tunnels WHERE id=$1`, f.lease)
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.billing_workspaces WHERE team_id=$1`, team)
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.teams WHERE team_id=$1`, team)
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.users WHERE id=$1`, boss)
	})
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@test.invalid','active')`, boss)
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,sso_required,sso_session_seconds) VALUES($1,$2,1,true,3600)`, team, boss)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active,sso_verified_at) VALUES($1,$2,1,'admin',true,NULL),($1,$3,1,'member',true,now())`, team, boss, f.owner)
	f.exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES('team:'||$1::text,$1,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour')`, team)
	testutil.MoveTunnel(t, f.store.SQL(), f.lease, team)
	check := func(when string, up, manages bool) {
		t.Helper()
		var allowed bool
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT paperboat.tunnel_management_allowed($1,$2)`, f.owner, f.lease).Scan(&allowed); err != nil {
			t.Fatal(err)
		}
		decisions, err := ingressprojection.SQLIngressSource{DB: f.store, ReadOnly: true}.Edge(f.ctx, f.node, f.epoch)
		if err != nil {
			t.Fatal(err)
		}
		serves := slices.ContainsFunc(decisions, func(d wire.IngressDecision) bool {
			return d.Binding.Hostname == f.host && d.Binding.Audience == "public"
		})
		if serves != up || allowed != manages {
			t.Errorf("%s: up=%v, its maker manages it=%v, want %v and %v", when, serves, allowed, up, manages)
		}
	}
	check("signed in", true, true)
	f.exec(`UPDATE paperboat.team_members SET sso_verified_at=now()-interval '2 hours' WHERE team_id=$1 AND account_id=$2`, team, f.owner)
	check("ran out", true, false)
	f.exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, team, f.owner)
	check("left the team", false, false)
}
