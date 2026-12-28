package planlimits

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

func testStore(t *testing.T) *db.DB {
	t.Helper()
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
	t.Cleanup(func() { store.Close() })
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	return store
}

func check(t *testing.T, store *db.DB, scope Scope, kind Kind) error {
	t.Helper()
	var out error
	if err := store.InTx(context.Background(), func(ctx context.Context, tx *db.Tx) error {
		out = CheckTx(ctx, tx, scope, kind)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func refused(t *testing.T, err error, plan Plan, limit int) {
	t.Helper()
	var l *LimitError
	if !errors.As(err, &l) || l.Plan != plan || l.Limit != limit || l.Code() == "" {
		t.Fatalf("want a %s refusal at %d, got %v", plan, limit, err)
	}
}

// Machines at the user-decided defaults: Free 100 (the 100th is admitted, the 101st refused),
// revoked and deleted never count, Pro 1,000, a team only meets its hidden ceiling.
func TestMachineLimitsAtTheirBoundariesPostgres(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	Configure(config.Default().Billing.Limits, "https://console.example.test/billing")
	x := fmt.Sprint(time.Now().UnixNano())
	user, team := "pl_u_"+x, "pl-t-"+x
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.user_machines WHERE user_id=$1`, user)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.billing_workspaces WHERE user_id=$1`, user)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.teams WHERE team_id=$1`, team)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.users WHERE id=$1`, user)
	})
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	machines := func(from, to int, extra string) {
		t.Helper()
		exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state`+extra+`)
 SELECT $1||i,$2,$1||i,'pl-'||i,'linux','amd64','/w','online','occupied'`+map[string]string{"": "", ",revoked_at": ",now()", ",owner_team_id": ",'" + team + "'"}[extra]+` FROM generate_series($3::int,$4::int) i`, "pl_m_"+x+"_", user, from, to)
	}
	personal := Scope{Account: user}
	machines(1, 99, "")
	if err := check(t, store, personal, Machines); err != nil {
		t.Fatalf("99 machines, the 100th must be admitted: %v", err)
	}
	machines(100, 100, "")
	refused(t, check(t, store, personal, Machines), Free, 100)
	machines(101, 140, ",revoked_at")
	exec(`UPDATE paperboat.user_machines SET deleted_at=now() WHERE id=$1`, "pl_m_"+x+"_100")
	if err := check(t, store, personal, Machines); err != nil {
		t.Fatalf("revoked and deleted machines counted: %v", err)
	}
	machines(150, 150, "")
	refused(t, check(t, store, personal, Machines), Free, 100)
	exec(`INSERT INTO paperboat.billing_workspaces(id,user_id,provider_customer_id,provider_subscription_id,product_code,state,quantity,period_start,period_end) VALUES($1,$2,$3,$4,'pro-month','active',1,now()-interval '1 day',now()+interval '29 days')`, "personal:"+user, user, "cus_pl_"+x, "sub_pl_"+x)
	if err := check(t, store, personal, Machines); err != nil {
		t.Fatalf("Pro must allow more than 100: %v", err)
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, user)
	machines(200, 349, ",owner_team_id")
	if err := check(t, store, Scope{Team: team}, Machines); err != nil {
		t.Fatalf("a team with 150 machines is far below its ceiling: %v", err)
	}
	var usage map[Kind]Usage
	if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var err error
		usage, err = UsageTx(ctx, tx, Scope{Team: team})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if u := usage[Machines]; u.Used != 150 || u.Limit != nil {
		t.Fatalf("team usage %+v, want 150 used and no advertised limit", u)
	}
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.Machines = 150 })
	refused(t, check(t, store, Scope{Team: team}, Machines), Team, 150)
}

// Temporary and lasting tunnels count together, only while active; an ended or expired one never counts; open browser terminals count distinct
// terminal sessions, so a reconnect or another viewer of an open terminal is always admitted.
func TestPublicationAndBrowserTerminalLimitsPostgres(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	limits.SetForTest(t, limits.Free, func(l *limits.Limits) { l.Publications, l.BrowserTerminals = 2, 1 })
	x := fmt.Sprint(time.Now().UnixNano())
	user, machine := "pl_pu_"+x, "pl_pm_"+x
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		for _, q := range []string{`DELETE FROM paperboat.native_usage_authorities WHERE machine_id=$1`, `DELETE FROM paperboat.tunnels WHERE created_by_host_id=$1`, `DELETE FROM paperboat.user_machines WHERE id=$1`} {
			_, _ = store.SQL().ExecContext(bg, q, machine)
		}
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.users WHERE id=$1`, user)
	})
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state) VALUES($1,$2,$1,'pl-pub','linux','amd64','/w','online','occupied')`, machine, user)
	exec(`UPDATE paperboat.user_machines SET online=true WHERE id=$1`, machine)
	personal := Scope{Account: user}
	past := time.Now().Add(-time.Minute)
	leased := func(name string, l testutil.LeasedTunnel) {
		t.Helper()
		l.ID, l.Host, l.Account, l.Machine = "pl_"+name+"_"+x, "pl-"+name+"-"+x+".tunnels.example.test", user, machine
		l.Insert(t, store.SQL())
	}
	leased("stopped", testutil.LeasedTunnel{EndReason: "stopped"})
	// Ran out, and the worker has not deleted them yet: they serve nothing any more, so they hold no place.
	leased("lapsed", testutil.LeasedTunnel{Created: past.Add(-time.Hour), Deadline: past})
	leased("expired", testutil.LeasedTunnel{Created: past.Add(-time.Hour), Deadline: past, Expires: past})
	leased("live", testutil.LeasedTunnel{})
	if err := check(t, store, personal, Publications); err != nil {
		t.Fatalf("one running temporary tunnel of 2: %v", err)
	}
	exec(`INSERT INTO paperboat.tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,desired_state) VALUES($1,$2,'t',$5,$4,$3,$2,'active')`, "pl_tn_"+x, user, machine, "https://pltn-"+x+".tunnel.example.test", "endpoint_"+uuid.NewString())
	refused(t, check(t, store, personal, Publications), Free, 2)
	// A tunnel that is on counts (user rule): its machine plays no part.
	exec(`UPDATE paperboat.user_machines SET online=false,state='offline' WHERE id=$1`, machine)
	refused(t, check(t, store, personal, Publications), Free, 2)
	exec(`UPDATE paperboat.user_machines SET online=true,state='online' WHERE id=$1`, machine)
	exec(`UPDATE paperboat.tunnels SET desired_state='deleted',deleted_at=now() WHERE id=$1`, "pl_tn_"+x)
	if err := check(t, store, personal, Publications); err != nil {
		t.Fatalf("a deleted tunnel counted: %v", err)
	}
	admit := func(attachment, terminal string) {
		t.Helper()
		exec(`INSERT INTO paperboat.native_usage_authorities(access_session_id,machine_id,installation_generation,workspace_id,resource_kind,resource_id,resource_name,machine_name,capabilities,admitted_at,expires_at,retain_until,edge_node_id)
 VALUES($1,$2,1,$3,'terminal',$4,'t','pl-pub',ARRAY['terminal'],now(),now()+interval '5 minutes',now()+interval '7 days','node_pl')`, attachment, machine, "personal:"+user, terminal)
	}
	browser := func(terminal string) error {
		t.Helper()
		var out error
		if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			out = CheckBrowserTerminalTx(ctx, tx, personal, terminal)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if err := browser("term_a_" + x); err != nil {
		t.Fatalf("first browser terminal: %v", err)
	}
	admit("att_a1_"+x, "term_a_"+x)
	if err := browser("term_a_" + x); err != nil {
		t.Fatalf("reconnect to the open terminal: %v", err)
	}
	refused(t, browser("term_b_"+x), Free, 1)

	// A workspace on its own edges has no limit on tunnels.
	exec(`INSERT INTO paperboat.tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,desired_state) VALUES($1,$2,'t',$5,$4,$3,$2,'active')`, "pl_tn2_"+x, user, machine, "https://pltn2-"+x+".tunnel.example.test", "endpoint_"+uuid.NewString())
	refused(t, check(t, store, personal, Publications), Free, 2)
	exec(`INSERT INTO paperboat.selfhost_pool_policies(capability,mode,scope_kind,scope_id,installation_ids) VALUES('tunnel','self-hosted-only','account',$1,'{}')`, user)
	if err := check(t, store, personal, Publications); err != nil {
		t.Fatalf("a self-hosted workspace was limited to its plan's tunnels: %v", err)
	}
	// Browser terminals always go through Paperboat's edges: the plan's limit still applies on your own edges.
	refused(t, browser("term_b_"+x), Free, 1)
	usage := func(kind Kind) Usage {
		t.Helper()
		var out map[Kind]Usage
		if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			var err error
			out, err = UsageTx(ctx, tx, personal)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out[kind]
	}
	for _, kind := range []Kind{Publications, RawTunnels} {
		if u := usage(kind); u.Limit != nil || !u.SelfHosted {
			t.Fatalf("%s usage on its own edges = %+v, want no limit and self_hosted", kind, u)
		}
	}
	if u := usage(BrowserTerminals); u.Limit == nil || *u.Limit != 1 || u.SelfHosted {
		t.Fatalf("browser terminals keep the plan limit on your own edges: %+v", u)
	}
	if u := usage(Machines); u.Limit == nil || u.SelfHosted {
		t.Fatalf("machines are not an edge limit: %+v", u)
	}
	exec(`DELETE FROM paperboat.selfhost_pool_policies WHERE scope_id=$1`, user)
	refused(t, check(t, store, personal, Publications), Free, 2)
}

// Tunnels with public TCP or UDP (user decisions 2026-11-28, 2026-12-23): Free 0, Pro 10 per account, a team 10 per paid seat
// pooled, one count for both; only live ones count and a workspace on a self-hosted edge is not limited.
func TestRawTunnelLimitsPostgres(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	Configure(config.Default().Billing.Limits, "https://console.example.test/billing")
	t.Cleanup(func() { Configure(config.Default().Billing.Limits, "") })
	x := fmt.Sprint(time.Now().UnixNano())
	user, other, team, machine := "pl_tu_"+x, "pl_to_"+x, "pl-tt-"+x, "pl_tm_"+x
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		for _, c := range []struct {
			query string
			arg   string
		}{
			{`DELETE FROM paperboat.tunnel_routes WHERE tunnel_id LIKE $1`, "pl_tt_" + x + "_%"},
			{`DELETE FROM paperboat.tunnels WHERE created_by_host_id=$1`, machine},
			{`DELETE FROM paperboat.selfhost_pool_policies WHERE scope_id=$1`, user},
			{`DELETE FROM paperboat.billing_workspaces WHERE team_id=$1`, team},
			{`DELETE FROM paperboat.billing_workspaces WHERE user_id=$1`, user},
			{`DELETE FROM paperboat.teams WHERE team_id=$1`, team},
			{`DELETE FROM paperboat.user_machines WHERE id=$1`, machine},
			{`DELETE FROM paperboat.users WHERE id=$1 OR id=$2`, user},
		} {
			args := []any{c.arg}
			if strings.Contains(c.query, "$2") {
				args = append(args, other)
			}
			_, _ = store.SQL().ExecContext(bg, c.query, args...)
		}
	})
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active'),($2,$2,$2||'@example.test','active')`, user, other)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online) VALUES($1,$2,$1,'pl-tcp','linux','amd64','/w','online','occupied',true)`, machine, user)
	port := 20000 + int(time.Now().UnixNano()%7000)
	next := 0
	// tunnelTCP adds one tunnel with a public TCP route, owned by the team when team is set.
	tunnelTCP := func(team string) string {
		t.Helper()
		next++
		id := fmt.Sprintf("pl_tt_%s_%d", x, next)
		exec(`INSERT INTO paperboat.tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,desired_state,owner_team_id)
 VALUES($1,$2,$1,'endpoint_'||gen_random_uuid()::text,'https://'||replace($1,'_','-')||'.example.test',$3,$2,'active',NULLIF($4,''))`, id, user, machine, team)
		exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,preserve_host,created_by_actor_id,updated_by_actor_id,public_tcp_listener_id,public_tcp_port)
 VALUES('rte_'||$1,$1,'default','tcp','managed',replace($1,'_','-')||'.example.test','tcp','127.0.0.1:1',false,$2,$2,'listener_'||$1,$3)`, id, user, port+next)
		return id
	}
	personal := Scope{Account: user}
	// Free includes none (user decision 2026-11-28): the first one is refused with limit 0.
	refused(t, check(t, store, personal, RawTunnels), Free, 0)
	var refusal *LimitError
	if !errors.As(check(t, store, personal, RawTunnels), &refusal) || refusal.Code() != "raw_tunnels_limit_reached" || refusal.BillingURL == "" {
		t.Fatalf("refusal %+v", refusal)
	}
	// One made before the decision keeps existing (it is counted as used) and new ones stay refused.
	first := tunnelTCP("")
	if u := func() Usage {
		var out map[Kind]Usage
		if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) { out, err = UsageTx(ctx, tx, personal); return }); err != nil {
			t.Fatal(err)
		}
		return out[RawTunnels]
	}(); u.Used != 1 || u.Limit == nil || *u.Limit != 0 {
		t.Fatalf("Free usage with a pre-existing tunnel %+v, want 1 of 0", u)
	}
	refused(t, check(t, store, personal, RawTunnels), Free, 0)
	// No change for private access and public HTTP on Free: a tcp_private route is never counted and a new
	// tunnel (HTTP) still fits the publications limit.
	exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,origin_scheme,origin_address,preserve_host,created_by_actor_id,updated_by_actor_id)
 VALUES('rte_private_'||$1,$1,'private','private_tcp','catch_all','tcp','127.0.0.1:2',false,$2,$2)`, first, user)
	if u := func() Usage {
		var out map[Kind]Usage
		if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) { out, err = UsageTx(ctx, tx, personal); return }); err != nil {
			t.Fatal(err)
		}
		return out[RawTunnels]
	}(); u.Used != 1 {
		t.Fatalf("a private TCP route counted as public TCP: %+v", u)
	}
	if err := check(t, store, personal, Publications); err != nil {
		t.Fatalf("a public HTTP tunnel on Free was refused: %v", err)
	}
	exec(`DELETE FROM paperboat.tunnel_routes WHERE id='rte_private_'||$1`, first)
	// TCP and UDP on one tunnel count once, and so does UDP alone (user decision 2026-12-23).
	addUDP := func(id string) {
		t.Helper()
		exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,preserve_host,created_by_actor_id,updated_by_actor_id,public_tcp_listener_id,public_tcp_port,idle_timeout_ms)
 SELECT 'rte_udp_'||$1,$1,'udp','udp','managed',match_hostname,'udp','127.0.0.1:2',false,$2,$2,'listener_udp_'||$1,public_tcp_port,300000 FROM paperboat.tunnel_routes WHERE id='rte_'||$1`, id, user)
	}
	used := func() int {
		t.Helper()
		var out map[Kind]Usage
		if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) { out, err = UsageTx(ctx, tx, personal); return }); err != nil {
			t.Fatal(err)
		}
		return out[RawTunnels].Used
	}
	addUDP(first)
	if n := used(); n != 1 {
		t.Fatalf("a tunnel with TCP and UDP counts as %d", n)
	}
	exec(`UPDATE paperboat.tunnel_routes SET desired_state='deleted',deleted_at=now() WHERE id='rte_'||$1`, first)
	if n := used(); n != 1 {
		t.Fatalf("a tunnel with UDP alone counts as %d", n)
	}
	// checkRoute is the check a new public TCP or UDP route of the tunnel meets.
	checkRoute := func(scope Scope, id string) error {
		return store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return CheckRawTunnelTx(ctx, tx, scope, id) })
	}
	if err := checkRoute(personal, first); err != nil {
		t.Fatalf("a second route on a counted tunnel was refused: %v", err)
	}
	// Only live ones count on Pro below: delete the pre-existing one.
	exec(`UPDATE paperboat.tunnel_routes SET desired_state='deleted',deleted_at=now() WHERE tunnel_id=$1`, first)
	// Free on a self-hosted tunnel edge (the workspace edge mode decides where its tunnels are served; a
	// self-host placement exists only in that mode): public TCP is allowed on any plan, not counted.
	tunnelTCP("")
	refused(t, check(t, store, personal, RawTunnels), Free, 0)
	refused(t, checkRoute(personal, first), Free, 0) // its routes are gone
	node := "pl_sh_" + x
	exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,public_ingress_ipv4,public_ingress_verified_at)
 VALUES($1,'default','1.0','epoch','ready',true,now()+interval '10 minutes','home',$1,ARRAY['edge'],ARRAY['http2'],0,now(),now()+interval '1 hour','192.0.2.1',now())`, node)
	exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
 VALUES($1,$1,decode(repeat(md5($1),2),'hex'),decode(repeat(md5($1||'h'),2),'hex'),'\x00',$1,'tunnel','account',$2,$1,true)`, node, user)
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.selfhost_installations WHERE id=$1`, node)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, node)
	})
	testutil.OwnRegionDomain(t, store.SQL(), user, "", "home")
	exec(`INSERT INTO paperboat.selfhost_pool_policies(capability,mode,scope_kind,scope_id,installation_ids) VALUES('tunnel','self-hosted-only','account',$1,ARRAY[$2])`, user, node)
	if err := checkRoute(personal, "a new tunnel"); err != nil {
		t.Fatalf("a self-hosted workspace was limited: %v", err)
	}
	exec(`UPDATE paperboat.tunnels SET desired_state='active' WHERE account_id=$1`, user)
	exec(`DELETE FROM paperboat.selfhost_pool_policies WHERE scope_id=$1`, user)
	// Pro: 10 per account.
	exec(`INSERT INTO paperboat.billing_workspaces(id,user_id,provider_customer_id,provider_subscription_id,product_code,state,quantity,period_start,period_end) VALUES($1,$2,$3,$4,'pro-month','active',1,now()-interval '1 hour',now()+interval '1 hour')`, "bw_p_"+x, user, "cus_"+x, "sub_"+x)
	for i := range 8 {
		id := tunnelTCP("")
		if i%2 == 0 { // some with both, some with UDP alone
			addUDP(id)
		}
		if i%4 == 0 {
			exec(`UPDATE paperboat.tunnel_routes SET desired_state='deleted',deleted_at=now() WHERE id='rte_'||$1`, id)
		}
	}
	if err := check(t, store, personal, RawTunnels); err != nil {
		t.Fatalf("9 of 10 on Pro: %v", err)
	}
	tenth := tunnelTCP("")
	refused(t, checkRoute(personal, "the 11th tunnel"), Pro, 10)
	if err := checkRoute(personal, tenth); err != nil {
		t.Fatalf("a UDP route on a tunnel with TCP was refused at the limit: %v", err)
	}
	// Whether its machine is online plays no part.
	exec(`UPDATE paperboat.user_machines SET online=false WHERE id=$1`, machine)
	refused(t, check(t, store, personal, RawTunnels), Pro, 10)
	exec(`UPDATE paperboat.user_machines SET online=true WHERE id=$1`, machine)
	// No change for paid public TCP on a self-hosted edge: Pro at its limit is still allowed there.
	exec(`INSERT INTO paperboat.selfhost_pool_policies(capability,mode,scope_kind,scope_id,installation_ids) VALUES('tunnel','self-hosted-only','account',$1,ARRAY[$2])`, user, node)
	if err := check(t, store, personal, RawTunnels); err != nil {
		t.Fatalf("Pro on a self-hosted edge was limited: %v", err)
	}
	exec(`DELETE FROM paperboat.selfhost_pool_policies WHERE scope_id=$1`, user)
	usage := func(scope Scope) Usage {
		t.Helper()
		var out map[Kind]Usage
		if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			var err error
			out, err = UsageTx(ctx, tx, scope)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out[RawTunnels]
	}
	if u := usage(personal); u.Used != 10 || u.Limit == nil || *u.Limit != 10 {
		t.Fatalf("Pro usage %+v, want 10 of 10", u)
	}
	// Team: 10 per paid seat, pooled; the personal tunnels above are not the team's.
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, user)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour')`, "bw_t_"+x, team)
	teamScope := Scope{Account: user, Team: team}
	for i := 0; i < 19; i++ {
		tunnelTCP(team)
	}
	if err := check(t, store, teamScope, RawTunnels); err != nil {
		t.Fatalf("19 of 20 on a two-seat team: %v", err)
	}
	tunnelTCP(team)
	refused(t, check(t, store, teamScope, RawTunnels), Team, 20)
	if u := usage(Scope{Team: team}); u.Used != 20 || u.Limit == nil || *u.Limit != 20 {
		t.Fatalf("team usage %+v, want 20 of 20 (10 per paid seat)", u)
	}
	teamNode := "pl_sht_" + x
	exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,public_ingress_ipv4,public_ingress_verified_at)
 VALUES($1,'default','1.0','epoch','ready',true,now()+interval '10 minutes','home',$1,ARRAY['edge'],ARRAY['http2'],0,now(),now()+interval '1 hour','192.0.2.1',now())`, teamNode)
	exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
 VALUES($1,$1,decode(repeat(md5($1),2),'hex'),decode(repeat(md5($1||'h'),2),'hex'),'\x00',$1,'tunnel','team',$2,$1,true)`, teamNode, team)
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.selfhost_installations WHERE id=$1`, teamNode)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, teamNode)
	})
	testutil.OwnRegionDomain(t, store.SQL(), user, team, "home")
	exec(`INSERT INTO paperboat.selfhost_pool_policies(capability,mode,scope_kind,scope_id,installation_ids) VALUES('tunnel','self-hosted-only','team',$1,ARRAY[$2])`, team, teamNode)
	if u := usage(Scope{Team: team}); u.Limit != nil {
		t.Fatalf("a self-hosted team is not limited, usage %+v", u)
	}
	if err := check(t, store, teamScope, RawTunnels); err != nil {
		t.Fatalf("a team on a self-hosted edge was limited: %v", err)
	}
	exec(`DELETE FROM paperboat.selfhost_pool_policies WHERE scope_id=$1`, team)
}
