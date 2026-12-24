package browseraccess

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

type privatePolicyFixture struct {
	t                                *testing.T
	ctx                              context.Context
	store                            *db.DB
	svc                              *Service
	suffix, owner, machine           string
	listed, domain, subdomain, other string
	unverified                       string
	users                            []string
	now                              time.Time
}

func newPrivatePolicyFixture(t *testing.T) *privatePolicyFixture {
	t.Helper()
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
	svc, err := NewService(store, "https://login.example.test")
	if err != nil {
		t.Fatal(err)
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	f := &privatePolicyFixture{t: t, ctx: ctx, store: store, svc: svc, suffix: suffix, now: time.Now().UTC().Truncate(time.Microsecond),
		owner: "usr_pp_owner_" + suffix, machine: "mch_pp_" + suffix, listed: "usr_pp_listed_" + suffix, domain: "usr_pp_domain_" + suffix,
		subdomain: "usr_pp_sub_" + suffix, other: "usr_pp_other_" + suffix, unverified: "usr_pp_unverified_" + suffix}
	svc.now = func() time.Time { return f.now }
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.control_environments WHERE id=$1`, "env_pp_"+suffix)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.user_machines WHERE id=$1`, f.machine)
		for _, user := range f.users {
			_, _ = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.users WHERE id=$1`, user)
		}
	})
	for _, user := range []struct {
		id, email string
		verified  bool
	}{
		{f.owner, "owner-" + suffix + "@owner.test", true},
		{f.listed, "Guest@Partner.test", true},
		{f.domain, "Anyone@Company.test", true},
		{f.subdomain, "anyone@sub.company.test", true},
		{f.other, "other@partner.test", true},
		{f.unverified, "second@company.test", false},
	} {
		f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,email_verified,status) VALUES($1,$1,$2,$3,'active')`, user.id, user.email, user.verified)
		f.exec(`INSERT INTO paperboat.sessions(id,user_id,session_hash,csrf_hash,expires_at) VALUES($1,$2,$3,$4,$5)`, "ses_"+user.id, user.id, "hash_"+user.id, "csrf_"+user.id, f.now.Add(time.Hour))
		f.users = append(f.users, user.id)
	}
	key := sha256.Sum256([]byte("private-policy-machine-key:" + suffix))
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,public_identity_key,installation_generation,worker_generation,worker_service_scope,connector_state) VALUES($1,$2,$3,'linux','amd64','/workspace','online','occupied',true,$4,1,1,'system','ready')`, f.machine, f.owner, "env_pp_"+suffix, base64.RawURLEncoding.EncodeToString(key[:]))
	return f
}

func (f *privatePolicyFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.store.SQL().ExecContext(f.ctx, query, args...); err != nil {
		f.t.Fatal(err)
	}
}

// leased seeds a ready temporary tunnel of the given native access mode. leasedRoute is its one route.
func (f *privatePolicyFixture) leased(name, mode, team string) (id, host string) {
	f.t.Helper()
	return f.leasedAt(name, mode, team, "foreground", "")
}

func leasedRoute(id string) string { return testutil.LeasedTunnel{ID: id}.Route() }

// leasedAt seeds one with the lease's owner session kind and, when set, its address.
func (f *privatePolicyFixture) leasedAt(name, mode, team, sessionKind, address string) (id, host string) {
	f.t.Helper()
	serial := fmt.Sprint(time.Now().UnixNano())
	id, node, epoch := "tun_pl_"+name+"_"+serial, "edge-pp-"+serial, "epoch-pp-"+serial
	seed := "pp_" + name + "_" + serial
	host = "pv-" + strings.ReplaceAll(seed, "_", "-") + ".tunnels.example.test"
	if address != "" {
		host = address
	}
	f.t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.browser_access_sessions WHERE resource_id=$1`, id)
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.browser_access_transactions WHERE resource_id=$1`, id)
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.tunnels WHERE id=$1`, id)
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, node)
	})
	f.exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,endpoint_host,endpoint_tcp_port,endpoint_quic_port,carrier_endpoint_host,carrier_endpoint_tcp_port,carrier_endpoint_quic_port,carrier_server_spki_sha256,carrier_server_certificate_chain_pem,state,ready,capacity,last_heartbeat_at) VALUES($1,'test','1.0',$2,'edge.example.test',24001,24002,'edge.example.test',25001,25002,'sha256:'||repeat('b',64),'test-public-certificate-chain','ready',true,'{}',now())`, node, epoch)
	testutil.LeasedTunnel{ID: id, Host: host, Account: f.owner, Team: team, Machine: f.machine, Session: "owner-session-" + serial, SessionKind: sessionKind, AccessMode: mode, Created: f.now, Deadline: f.now.Add(time.Hour), Ready: true}.Insert(f.t, f.store.SQL())
	var publicKey string
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT public_identity_key FROM paperboat.user_machines WHERE id=$1`, f.machine).Scan(&publicKey); err != nil {
		f.t.Fatal(err)
	}
	testutil.ServedLease{Suffix: seed, Tunnel: id, Account: f.owner, Machine: f.machine, Node: node, Epoch: epoch, PublicKey: publicKey, AccessMode: mode, Now: f.now}.Serve(f.t, f.exec)
	return id, host
}

func (f *privatePolicyFixture) tunnel(name, mode string) (id, route, host string) {
	f.t.Helper()
	return f.tunnelOwned(name, mode, "")
}

// tunnelOwned seeds one that a Team owns when team is set; a tunnel's owner cannot change later.
func (f *privatePolicyFixture) tunnelOwned(name, mode, team string) (id, route, host string) {
	f.t.Helper()
	serial := fmt.Sprint(time.Now().UnixNano())
	id, route = "tun_pp_"+name+"_"+serial, "rte_pp_"+name+"_"+serial
	endpoint := "00000000-0000-4000-8000-" + serial[len(serial)-12:]
	host = endpoint + ".tunnels.example.test"
	f.t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.browser_access_sessions WHERE resource_id=$1`, id)
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.browser_access_transactions WHERE resource_id=$1`, id)
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.tunnels WHERE id=$1`, id)
	})
	f.exec(`INSERT INTO paperboat.tunnels(id,account_id,name,desired_state,access_mode,generation,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,summary_code,created_at,updated_at,owner_team_id) VALUES($1,$2,$1,'active',$3,1,$4,$5,$6,$2,'pending',$7,$7,NULLIF($8,''))`, id, f.owner, mode, "endpoint_"+endpoint, "https://"+host, f.machine, f.now, team)
	f.exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,path_prefix,priority,origin_scheme,origin_address,desired_state,generation,created_by_actor_id,updated_by_actor_id,created_at,updated_at) VALUES($1,$2,'web','http','managed',$3,'/',100,'http','127.0.0.1:3400','active',1,$4,$4,$5,$5)`, route, id, host, f.owner, f.now)
	return id, route, host
}

func (f *privatePolicyFixture) set(kind, id, audience string, generation int64, entries ...string) (ViewerPolicy, error) {
	return f.svc.SetViewerPolicy(f.ctx, SetViewerPolicyRequest{ActorAccountID: f.owner, ResourceKind: kind, ResourceID: id, Audience: audience, AllowedEmails: entries, ExpectedGeneration: generation})
}

func (f *privatePolicyFixture) signIn(user, host string) (string, error) {
	// A new service for each sign-in: the per-visitor limit would otherwise refuse the later ones at random.
	svc, err := NewService(f.store, "https://login.example.test")
	if err != nil {
		return "", err
	}
	svc.now = f.svc.now
	return issueBrowserTokenResult(svc, f.ctx, user, "ses_"+user, host, "/", f.now)
}

func (f *privatePolicyFixture) admits(host string, want map[string]bool) {
	f.t.Helper()
	for user, allowed := range want {
		_, err := f.signIn(user, host)
		if allowed && err != nil {
			f.t.Errorf("%s was refused: %v", user, err)
		}
		if !allowed && !errors.Is(err, ErrAccessDenied) {
			f.t.Errorf("%s = %v, want access denied", user, err)
		}
	}
}

func (f *privatePolicyFixture) policies(id string) (count int) {
	f.t.Helper()
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.browser_viewer_policies WHERE resource_id=$1`, id).Scan(&count); err != nil {
		f.t.Fatal(err)
	}
	return count
}

func TestPrivateTemporaryTunnelAllowListPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	id, host := f.leased("list", "private", "")
	f.admits(host, map[string]bool{f.owner: true, f.listed: false, f.domain: false})

	if _, err := f.set("tunnel", id, AudiencePublic, 0); !errors.Is(err, ErrPolicyWidening) {
		t.Fatalf("a private tunnel made public = %v, want ErrPolicyWidening", err)
	}
	if _, err := f.set("tunnel", id, AudienceSpecificEmails, 0, "*"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a bare wildcard = %v, want ErrInvalid", err)
	}
	if f.policies(id) != 0 {
		t.Fatal("a refused policy was saved")
	}
	policy, err := f.set("tunnel", id, AudienceSpecificEmails, 0, "guest@partner.test", "*@company.test")
	if err != nil || !policy.Configured || policy.Generation != 1 || policy.NativeAccessMode != "private" {
		t.Fatalf("private allow list = %#v, %v", policy, err)
	}
	f.admits(host, map[string]bool{f.owner: true, f.listed: true, f.domain: true, f.subdomain: false, f.other: false, f.unverified: false})

	token, err := f.signIn(f.domain, host)
	if err != nil {
		t.Fatal(err)
	}
	authorize := func() (Authorization, error) {
		return f.svc.Authorize(f.ctx, AuthorizeRequest{Token: token, Host: host, ResourceKind: "tunnel", ResourceID: id, RouteID: leasedRoute(id)})
	}
	grant, err := authorize()
	if err != nil || grant.AccessMode != "private" || grant.AccountID != f.domain || grant.OwnerAccountID != f.owner {
		t.Fatalf("a listed viewer's authorization = %#v, %v", grant, err)
	}
	// The machine's own check of the edge's decision admits the same viewer.
	if _, err = f.svc.AuthorizeGrant(f.ctx, grant.GrantID, host, "tunnel", id, leasedRoute(id)); err != nil {
		t.Fatalf("the listed viewer's grant was refused: %v", err)
	}
	// A listed viewer gets viewing only, never an access key.
	if _, err = f.svc.CreateAccessKey(f.ctx, f.domain, "tunnel", id, "viewer"); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("a listed viewer's access key = %v, want ErrNotAuthorized", err)
	}
	if _, err = f.set("tunnel", id, AudienceOwner, 1); err != nil {
		t.Fatal(err)
	}
	if _, err = authorize(); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("a viewer taken off the list kept the session: %v", err)
	}
	if _, err = f.svc.AuthorizeGrant(f.ctx, grant.GrantID, host, "tunnel", id, leasedRoute(id)); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("a viewer taken off the list kept the grant: %v", err)
	}
	f.admits(host, map[string]bool{f.owner: true, f.listed: false, f.domain: false})

	// Deleting the tunnel deletes its policy and the addresses in it.
	f.exec(`DELETE FROM paperboat.browser_access_sessions WHERE resource_id=$1`, id)
	f.exec(`DELETE FROM paperboat.browser_access_transactions WHERE resource_id=$1`, id)
	f.exec(`DELETE FROM paperboat.tunnels WHERE id=$1`, id)
	if f.policies(id) != 0 {
		t.Fatal("the policy outlived its tunnel")
	}
}

// Sign-in and saving a list of viewers do not wait for the tunnel's readiness,
// which waits for every holder and the host's retry (india/anvit 2026-12-17 02:40Z: ~6 s behind us-west-1).
func TestPrivateTemporaryTunnelSignInBeforeReadinessPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	id, host := f.leased("early", "private", "")
	f.exec(`UPDATE paperboat.tunnels SET summary_code='pending' WHERE id=$1`, id)
	f.admits(host, map[string]bool{f.owner: true, f.listed: false})
	if _, err := f.set("tunnel", id, AudienceSpecificEmails, 0, "guest@partner.test"); err != nil {
		t.Fatalf("saving a list of viewers before readiness = %v", err)
	}
	f.admits(host, map[string]bool{f.owner: true, f.listed: true})
}

func TestTeamAndLazyTemporaryTunnelsTakeNoAllowListPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	f.pro()
	team, _ := f.leased("team", "team", "")
	if _, err := f.set("tunnel", team, AudienceSpecificEmails, 0, "*@company.test"); !errors.Is(err, ErrPolicyWidening) {
		t.Fatalf("team allow list = %v, want ErrPolicyWidening", err)
	}
	// A private access name's browser path never reads a viewer policy, so none can be saved for it.
	host := "lz-pp-" + f.suffix + ".local.example.test"
	f.exec(`INSERT INTO paperboat.lazy_access_policies(id,hostname,account_id,environment_id,machine_id,installation_generation,generation,target_scheme,target_address,access_mode,ownership_mode,expires_at,authorization_source) VALUES($1,$2,$3,$4,$5,1,1,'http','127.0.0.1:3000','private','persistent_port',now()+interval '1 hour','explicit')`, "lz_pp_"+f.suffix, host, f.owner, "env_pp_"+f.suffix, f.machine)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.lazy_access_policies WHERE id=$1`, "lz_pp_"+f.suffix)
	})
	// As lazy activation publishes it: a lease at the policy's own name.
	lazy, _ := f.leasedAt("lazy", "private", "", "lazy_runtime", host)
	if _, err := f.set("tunnel", lazy, AudienceSpecificEmails, 0, "*@company.test"); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("private access allow list = %v, want ErrNotAuthorized", err)
	}
}

func TestPrivateTunnelAllowListPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	id, route, host := f.tunnel("private", "private")
	if _, err := f.set("tunnel", id, AudienceSpecificEmails, 0, "guest@partner.test", "*@company.test"); err != nil {
		t.Fatalf("private tunnel allow list = %v", err)
	}
	f.admits(host, map[string]bool{f.owner: true, f.listed: true, f.domain: true, f.subdomain: false, f.other: false, f.unverified: false})
	var mode string
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT effective_access_mode FROM paperboat.current_tunnel_route_viewer_policy WHERE route_id=$1`, route).Scan(&mode); err != nil || mode != "private" {
		t.Fatalf("edge mode of a listed private tunnel = %q, %v", mode, err)
	}
	if _, err := f.set("tunnel", id, AudiencePublic, 1); !errors.Is(err, ErrPolicyWidening) {
		t.Fatalf("a private tunnel made public = %v, want ErrPolicyWidening", err)
	}
	// One route deleted leaves the list to the tunnel's other routes; the tunnel takes it along.
	f.exec(`DELETE FROM paperboat.browser_access_sessions WHERE resource_id=$1`, id)
	f.exec(`DELETE FROM paperboat.browser_access_transactions WHERE resource_id=$1`, id)
	f.exec(`DELETE FROM paperboat.tunnel_routes WHERE id=$1`, route)
	if f.policies(id) != 1 {
		t.Fatal("the tunnel's list went with one route")
	}
	f.exec(`DELETE FROM paperboat.tunnels WHERE id=$1`, id)
	if f.policies(id) != 0 {
		t.Fatal("the policy outlived its tunnel")
	}
}

// A public tunnel lifted to a public audience and later made private keeps a stored "public" audience. It admits the
// owner, who keeps access, and nobody else.
func TestStalePublicPolicyOnPrivateTunnelAdmitsOnlyTheOwnerPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	f.pro()
	id, _, host := f.tunnel("stale", "public")
	if _, err := f.set("tunnel", id, AudiencePublic, 0); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE paperboat.tunnels SET access_mode='private' WHERE id=$1`, id)
	f.admits(host, map[string]bool{f.owner: true, f.listed: false, f.domain: false})
}

// A team tunnel follows no list, whatever row it still has: the team's grants open it, and nobody on the list does.
func TestTeamTunnelFollowsNoListPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	team := f.paidTeam("toteam", f.other)
	id, route, host := f.tunnel("toteam", "private")
	f.bind(team, "tunnel", id, f.other)
	if _, err := f.set("tunnel", id, AudienceSpecificEmails, 0, "guest@partner.test", "*@company.test"); err != nil {
		t.Fatal(err)
	}
	f.admits(host, map[string]bool{f.listed: true, f.domain: true, f.other: false})
	f.exec(`UPDATE paperboat.tunnels SET access_mode='team' WHERE id=$1`, id)
	f.admits(host, map[string]bool{f.other: true, f.listed: false, f.domain: false})
	f.want("what the edge reads", "team true", `SELECT v.effective_access_mode||' '||(v.viewer_policy_generation=t.access_generation)::text FROM paperboat.current_tunnel_route_viewer_policy v JOIN paperboat.tunnels t ON t.id=$2 WHERE v.route_id=$1`, route, id)
	f.want("a limit on a public link", "false", `SELECT paperboat.public_link_limited('tunnel',$1,$2,$3,NULL)::text`, id, route, f.owner)
	// "Only its owner" is what private means: a row that a team tunnel ignores is never saved as if it held.
	if _, err := f.set("tunnel", id, AudienceOwner, 1); !errors.Is(err, ErrPolicyWidening) {
		t.Fatalf("a list on a team tunnel = %v, want ErrPolicyWidening", err)
	}
}

// On a Team's private temporary tunnel the list narrows the Team's own rules; it never adds someone they would refuse.
func TestTeamPrivateAllowListOnlyNarrowsPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	team := "team-pp-" + f.suffix
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.teams WHERE team_id=$1`, team)
	})
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, f.owner)
	for _, member := range []string{f.owner, f.domain, f.other} {
		f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, team, member)
	}
	f.exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',3,$3,$4)`, "ws_pp_"+f.suffix, team, f.now.Add(-time.Hour), f.now.Add(time.Hour))
	id, host := f.leased("owned", "private", team)
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'tunnel',$2,$3,true) ON CONFLICT DO NOTHING`, team, id, f.owner)
	for _, member := range []string{f.domain, f.other} {
		f.exec(`INSERT INTO paperboat.team_resource_grants(team_id,account_id,resource_kind,resource_id,permission,generation,active) VALUES($1,$2,'tunnel',$3,'use',1,true)`, team, member, id)
	}
	f.admits(host, map[string]bool{f.domain: true, f.other: true, f.listed: false})
	// guest@partner.test is listed but is not in the Team; other@partner.test is in the Team but not listed.
	if _, err := f.set("tunnel", id, AudienceSpecificEmails, 0, "guest@partner.test", "*@company.test"); err != nil {
		t.Fatal(err)
	}
	f.admits(host, map[string]bool{f.owner: true, f.domain: true, f.other: false, f.listed: false})
}

// listThenPublic saves an allow list on a public tunnel and then opens it to everyone again. The route stays public at
// the edge all along, which asks everyone for a sign-in or an access key while there is a list (user decision 2026-12-23).
func (f *privatePolicyFixture) listThenPublic(id, route, host string) {
	f.t.Helper()
	if _, err := f.set("tunnel", id, AudienceSpecificEmails, 0, "guest@partner.test", "*@company.test"); err != nil {
		f.t.Fatalf("allow list on a public tunnel = %v", err)
	}
	if mode := f.edgeMode(route); mode != "public" {
		f.t.Fatalf("edge mode of a listed public tunnel = %q, want public (the edge gates it)", mode)
	}
	f.admits(host, map[string]bool{f.owner: true, f.listed: true, f.domain: true, f.subdomain: false, f.other: false, f.unverified: false})
	if _, err := f.set("tunnel", id, AudiencePublic, 1); err != nil {
		f.t.Fatalf("clearing the list back to public = %v", err)
	}
	if mode := f.edgeMode(route); mode != "public" {
		f.t.Fatalf("edge mode after clearing back to public = %q", mode)
	}
	f.takesNoSignIn(host, ErrNotAuthorized)
}

func TestPaidPublicTunnelTakesAnAllowListAndClearsBackToPublicPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.billing_workspaces WHERE id=$1`, "personal:"+f.owner)
	})
	f.exec(`INSERT INTO paperboat.billing_workspaces(id,user_id,provider_customer_id,provider_subscription_id,product_code,state,quantity,period_start,period_end) VALUES($1,$2,$3,$4,'pro-month','active',1,$5,$6)`, "personal:"+f.owner, f.owner, "cus_pb_"+f.suffix, "sub_pb_"+f.suffix, f.now.Add(-time.Hour), f.now.Add(time.Hour))
	team := f.paidTeam("listpublic")
	for _, plan := range []struct{ name, team string }{{"pro", ""}, {"team", team}} {
		t.Run(plan.name, func(t *testing.T) {
			g := *f
			g.t = t
			id, route, host := g.tunnelOwned("lp"+plan.name, "public", plan.team)
			g.listThenPublic(id, route, host)
		})
	}
}

// Allow lists are not a paid feature: an account with no plan sets them too.
func TestFreeAccountSetsAllowListsPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	var plans int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.billing_workspaces WHERE user_id=$1`, f.owner).Scan(&plans); err != nil || plans != 0 {
		t.Fatalf("the free account has %d plans, %v", plans, err)
	}
	leased, leasedHost := f.leased("free", "private", "")
	if _, err := f.set("tunnel", leased, AudienceSpecificEmails, 0, "guest@partner.test", "*@company.test"); err != nil {
		t.Fatalf("allow list on a free private temporary tunnel = %v", err)
	}
	private, _, privateHost := f.tunnel("freeprivate", "private")
	if _, err := f.set("tunnel", private, AudienceSpecificEmails, 0, "guest@partner.test", "*@company.test"); err != nil {
		t.Fatalf("allow list on a free private tunnel = %v", err)
	}
	for _, host := range []string{leasedHost, privateHost} {
		f.admits(host, map[string]bool{f.owner: true, f.listed: true, f.domain: true, f.other: false})
	}
	// A free public tunnel takes a list too, and it cannot be
	// set back to "public": on the free plan browser visitors must sign in.
	public, publicRoute, publicHost := f.tunnel("freepublic", "public")
	if _, err := f.set("tunnel", public, AudienceSpecificEmails, 0, "guest@partner.test", "*@company.test"); err != nil {
		t.Fatalf("allow list on a free public tunnel = %v", err)
	}
	if mode := f.edgeMode(publicRoute); mode != "public" {
		t.Fatalf("edge mode of a listed free public tunnel = %q, want public (the edge gates it)", mode)
	}
	f.admits(publicHost, map[string]bool{f.owner: true, f.listed: true, f.domain: true, f.other: false})
	if _, err := f.set("tunnel", public, AudiencePublic, 1); !errors.Is(err, ErrPlanBrowserPublic) {
		t.Fatalf("free public audience = %v, want ErrPlanBrowserPublic", err)
	}
}
