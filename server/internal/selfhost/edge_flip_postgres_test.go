package selfhost

import (
	"context"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/edgeset"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

// Changing a workspace's edge ownership: running tunnels, temporary ones too, refuse it and are named (a browser terminal never does: it always uses Paperboat's edges);
// once they are stopped the flip repoints the domains of what is left (a paused tunnel, an expired temporary one) at the
// workspace's one own-<md5> name with a CNAME (never an A record), and back to the managed names, in the same transaction;
// it wakes the workspace's machines; and it is refused, changing nothing, while the new servers have no verified public address.
func TestEdgeFlipRepointsDomainsAndNamesLiveResourcesOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ctx := t.Context()
	if err = db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	edgeset.WakeBatch = 1
	t.Cleanup(func() { edgeset.WakeBatch = 1000 })
	stamp := randomIdentity()
	owner := "flip_owner_" + stamp
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v: %s", err, query)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$2,'active')`, owner, owner+"@example.test")
	machine := testutil.PublicationMachine(t, store.SQL(), owner)
	installation := scopedInstallationFixture(t, store, "edge-flip-test-key", owner, "tunnel")
	m1, m2 := "flip_m1_"+stamp, "flip_m2_"+stamp
	// Each managed node is a region of its own (the pair names two regions).
	r1, r2 := "flip_r1_"+stamp, "flip_r2_"+stamp
	for _, id := range []string{r1, r2} {
		exec(`INSERT INTO paperboat.operator_regions(id,display_name,enabled) VALUES($1,'Flip '||$1,true)`, id)
	}
	for _, id := range []string{m1, m2} {
		exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,endpoint_host,carrier_endpoint_host,carrier_endpoint_tcp_port,carrier_endpoint_quic_port,carrier_server_spki_sha256,carrier_server_certificate_chain_pem,tls_spki_sha256,public_ingress_verified_at)
VALUES($1,'default','1.0','epoch','ready',true,now(),CASE WHEN $1=$2 THEN $3 ELSE $4 END,$1,ARRAY['edge'],ARRAY['http3','http2'],0,now(),now()+interval '1 hour',$1||'.example.test','edge.example.test',7272,7273,'sha256:'||repeat('ab',32),'pem',decode(repeat('ab',32),'hex'),now())`, id, m1, r1, r2)
	}
	tunnel, route, leased := "flip_t_"+stamp, "flip_r_"+stamp, "flip_l_"+stamp
	tunnelEndpoint, leasedLabel := testutil.EndpointID("flip:"+stamp), testutil.EndpointLabel("flip-leased:"+stamp)
	managedTunnelTarget := testutil.EndpointLabel(tunnelEndpoint) + ".example.test"
	managedLeasedTarget := leasedLabel + ".tunnels.example.test"
	var name string // the workspace's one name, on Paperboat's edges and on its own
	if err = store.SQL().QueryRowContext(ctx, `SELECT paperboat.own_workspace_label_v1('account',$1)`, owner).Scan(&name); err != nil {
		t.Fatal(err)
	}
	tunnelTarget, leasedTarget := name+".example.test", name+".tunnels.example.test"
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM paperboat.native_usage_authorities WHERE workspace_id='personal:'||$1`,
			`DELETE FROM paperboat.tunnel_domains WHERE account_id=$1`,
			`DELETE FROM paperboat.tunnel_routes WHERE tunnel_id IN (SELECT id FROM paperboat.tunnels WHERE account_id=$1)`,
			`DELETE FROM paperboat.tunnels WHERE account_id=$1`,
			`DELETE FROM paperboat.workspace_edge_sets WHERE scope_id=$1`,
			`DELETE FROM paperboat.selfhost_pool_policies WHERE scope_id=$1`,
			`DELETE FROM paperboat.user_machines WHERE user_id=$1`,
			`DELETE FROM paperboat.users WHERE id=$1`,
		} {
			store.SQL().ExecContext(context.Background(), q, owner)
		}
		store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_tunnel_nodes WHERE id IN ($1,$2)`, m1, m2)
		store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.operator_regions WHERE id IN ($1,$2)`, r1, r2)
	})
	exec(`INSERT INTO paperboat.tunnels(id,account_id,name,desired_state,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,'api tunnel','active',$3,$4,$5,'actor')`, tunnel, owner, tunnelEndpoint, "https://"+managedTunnelTarget, machine)
	exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,created_by_actor_id,updated_by_actor_id) VALUES($1,$2,$1,'http','managed','managed.example.test','http','127.0.0.1:3000','actor','actor')`, route, tunnel)
	wsT := strings.ReplaceAll(uuid.NewString(), "-", "")
	exec(`INSERT INTO paperboat.workspace_domains(id,account_id,hostname,challenge_reference,ownership_state,created_by_actor_id) VALUES($1,$2,$3,'x','verified',$2)`, "wsd_"+wsT, owner, wsT+".example.test")
	exec(`INSERT INTO paperboat.tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_state,caa_state,conflict_state,workspace_domain_id) VALUES($1,$2,$3,$4,$5,'exact','dns:test',$6,'managed','ready','ready','clear',$7)`, "flip_td_"+stamp, owner, tunnel, route, "t."+stamp+".example.test", tunnelTarget, "wsd_"+wsT)
	testutil.LeasedTunnel{ID: leased, Host: managedLeasedTarget, Account: owner, Machine: machine, Created: time.Now().Add(-time.Hour)}.Insert(t, store.SQL())
	wsP := strings.ReplaceAll(uuid.NewString(), "-", "")
	exec(`INSERT INTO paperboat.workspace_domains(id,account_id,hostname,challenge_reference,ownership_state,created_by_actor_id) VALUES($1,$2,$3,'x','verified',$2)`, "wsd_"+wsP, owner, wsP+".example.test")
	exec(`INSERT INTO paperboat.tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_state,caa_state,conflict_state,workspace_domain_id) VALUES($1,$2,$3,'rte_'||$3||'_default',$4,'exact','dns:test',$5,'managed','ready','ready','clear',$6)`, "flip_pd_"+stamp, owner, leased, "p."+stamp+".example.test", leasedTarget, "wsd_"+wsP)
	exec(`INSERT INTO paperboat.native_usage_authorities(access_session_id,machine_id,installation_generation,workspace_id,resource_kind,resource_id,resource_name,machine_name,capabilities,admitted_at,expires_at,retain_until,edge_node_id)
 VALUES($1,$2,1,'personal:'||$3,'terminal',$4,'build shell','Work laptop',ARRAY['terminal'],now(),now()+interval '5 minutes',now()+interval '7 days',$5)`, "flip_att_"+stamp, machine, owner, "flip_term_"+stamp, m1)
	service := New(store, "edge-flip-test-key")
	selfHosted := Policy{Mode: "self-hosted-only", InstallationIDs: []string{installation.InstallationID}}

	// 1. Both tunnels run (and so does a browser terminal, which does not count): the refusal names both.
	var live *LivePublicationsError
	_, err = service.SetPool(ctx, owner, "tunnel", selfHosted)
	if !errors.As(err, &live) || live.Count != 2 || len(live.Items) != 2 || !errors.Is(err, ErrLiveEdgeModeChange) {
		t.Fatalf("live refusal: %v %+v", err, live)
	}
	names := map[string]LiveItem{}
	for _, item := range live.Items {
		names[item.ID] = item
	}
	if names[tunnel].Name != "api tunnel" || names[tunnel].Temporary || names[leased].Name != leasedLabel || !names[leased].Temporary {
		t.Fatalf("live items: %+v", live.Items)
	}
	// Nothing runs once the lease runs out and the other tunnel is paused.
	exec(`UPDATE paperboat.tunnel_leases SET lease_deadline=now()-interval '1 minute' WHERE tunnel_id=$1`, leased)
	exec(`UPDATE paperboat.tunnels SET desired_state='paused' WHERE id=$1`, tunnel)

	domain := func(id string) (target string, generation int64) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT dns_target,generation FROM paperboat.tunnel_domains WHERE id=$1`, id).Scan(&target, &generation); err != nil {
			t.Fatal(err)
		}
		return
	}
	// The owner's DNS records stay right through every switch.
	unchanged := func(when string) {
		t.Helper()
		for id, want := range map[string]string{"flip_td_" + stamp: tunnelTarget, "flip_pd_" + stamp: leasedTarget} {
			if target, generation := domain(id); target != want || generation != 1 {
				t.Fatalf("%s changed %s: target=%q generation %d, want %q", when, id, target, generation, want)
			}
		}
	}
	// 2. The new server has no verified public address: refused with its own message, nothing changed.
	if _, err = service.SetPool(ctx, owner, "tunnel", selfHosted); !errors.Is(err, ErrNewEdgesNotAddressable) {
		t.Fatalf("flip to servers without an address: %v", err)
	}
	unchanged("a refused flip")
	if mode, _ := service.PoolScoped(ctx, owner, "tunnel", Scope{}); mode.Mode != "managed-only" {
		t.Fatalf("a refused flip changed the pool: %+v", mode)
	}

	// 3. managed -> self-hosted: both domains keep pointing at the workspace's one name; machines are woken.
	exec(`UPDATE paperboat.control_tunnel_nodes SET endpoint_host='198.51.100.7',state='ready',ready=true,last_heartbeat_at=now(),registry_expires_at=now()+interval '1 hour',public_ingress_verified_at=now(),public_ingress_ipv4='198.51.100.7',carrier_endpoint_host='edge.example.test',carrier_endpoint_tcp_port=7272,carrier_endpoint_quic_port=7273,carrier_server_spki_sha256='sha256:'||repeat('ab',32),carrier_server_certificate_chain_pem='pem' WHERE id=$1`, installation.NodeID)
	// Asked before, the change names the web tunnel without a domain of its own, and nothing is changed by asking, also not while tunnels run.
	bare := "flip_bare_" + stamp
	bareEndpoint := testutil.EndpointID("flip-bare:" + stamp)
	exec(`INSERT INTO paperboat.tunnels(id,account_id,name,desired_state,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,'no domain','active',$3,$4,$5,'actor')`, bare, owner, bareEndpoint, "https://"+testutil.EndpointLabel(bareEndpoint)+".example.test", machine)
	exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,created_by_actor_id,updated_by_actor_id) VALUES('web_'||$1,$1,'web','http','managed','bare.example.test','http','127.0.0.1:3000','actor','actor')`, bare)
	asked, err := service.PreviewEdgePair(ctx, owner, Scope{Kind: "account", ID: owner}, "self_hosted", "", "")
	if err != nil || len(asked.NewAddresses) != 0 || len(asked.NeedDomain) != 1 || asked.NeedDomain[0].ID != bare {
		t.Fatalf("preview of own nodes: %+v %v", asked, err)
	}
	if mode, _ := service.PoolScoped(ctx, owner, "tunnel", Scope{}); mode.Mode != "managed-only" {
		t.Fatalf("a preview changed the pool: %+v", mode)
	}
	exec(`DELETE FROM paperboat.tunnel_routes WHERE tunnel_id=$1`, bare)
	exec(`DELETE FROM paperboat.tunnels WHERE id=$1`, bare)
	if _, err = service.SetPool(ctx, owner, "tunnel", selfHosted); err != nil {
		t.Fatal(err)
	}
	unchanged("the flip to self-hosted")
	var woken int
	if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='tunnels'`, machine).Scan(&woken); err != nil || woken != 1 {
		t.Fatalf("machine not woken by a pool flip: %d %v", woken, err)
	}

	// 4. self-hosted -> managed through a pair.
	// The stopped tunnel's public port is another tunnel's on Paperboat's edges: it gets a free one, and the answer says which.
	other, otherTunnel := "flip_other_"+stamp, "flip_ot_"+stamp
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, other)
	otherMachine := testutil.PublicationMachine(t, store.SQL(), other)
	otherEndpoint := testutil.EndpointID("flip-other:" + stamp)
	exec(`INSERT INTO paperboat.tunnels(id,account_id,name,desired_state,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,'other','paused',$3,$4,$5,'actor')`, otherTunnel, other, otherEndpoint, "https://"+testutil.EndpointLabel(otherEndpoint)+".example.test", otherMachine)
	var home string
	if err = store.SQL().QueryRowContext(ctx, `SELECT min(region) FROM paperboat.own_node_regions_v1 WHERE scope_id=$1`, owner).Scan(&home); err != nil {
		t.Fatal(err)
	}
	testutil.OwnRegionDomain(t, store.SQL(), owner, "", home)
	for _, id := range []string{tunnel, otherTunnel} {
		exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,preserve_host,created_by_actor_id,updated_by_actor_id,public_tcp_listener_id,public_tcp_port) VALUES('tcp_'||$1,$1,'tcp','tcp','managed','managed.example.test','tcp','127.0.0.1:22',false,'actor','actor','listener_'||$1,29011)`, id)
	}
	// Held in both regions: a pool change picks the workspace's first region by its id, which is random here.
	exec(`INSERT INTO paperboat.tunnel_public_ports(port,tunnel_id,owner,pool) SELECT 29011,$1,'account:'||$2,r FROM unnest(ARRAY[$3,$4]) r ON CONFLICT DO NOTHING`, otherTunnel, other, r1, r2)
	t.Cleanup(func() {
		store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.tunnel_public_ports WHERE owner IN ('account:'||$1,'account:'||$2)`, owner, other)
	})
	port := func(id string) (port int) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT public_tcp_port FROM paperboat.tunnel_routes WHERE id='tcp_'||$1`, id).Scan(&port); err != nil {
			t.Fatal(err)
		}
		return port
	}
	asked, err = service.PreviewEdgePair(ctx, owner, Scope{Kind: "account", ID: owner}, "managed", r1, r2)
	if err != nil || len(asked.NewAddresses) != 1 || asked.NewAddresses[0].NewRegion != "Flip "+r1 || asked.NewAddresses[0].NewAddress != "" || len(asked.NeedDomain) != 0 || port(tunnel) != 29011 {
		t.Fatalf("preview of Paperboat's nodes: %+v %v, port %d", asked, err, port(tunnel))
	}
	change, err := service.SetEdgePair(ctx, owner, Scope{Kind: "account", ID: owner}, "managed", r1, r2)
	if err != nil {
		t.Fatal(err)
	}
	moved := port(tunnel)
	if moved == 29011 || moved < edgeports.PublicTCPMin || moved > edgeports.PublicTCPMax || port(otherTunnel) != 29011 {
		t.Fatalf("ports after the flip: %d, and the other tunnel's %d", moved, port(otherTunnel))
	}
	if len(change.NewAddresses) != 1 || change.NewAddresses[0].Name != "api tunnel" || !strings.HasSuffix(change.NewAddresses[0].OldAddress, ":29011") || !strings.HasSuffix(change.NewAddresses[0].NewAddress, fmt.Sprintf(":%d", moved)) || change.NewAddresses[0].Protocol != "tcp" {
		t.Fatalf("the flip says: %+v, port %d", change.TunnelChanges, moved)
	}
	var held int
	if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.tunnel_public_ports WHERE tunnel_id=$1 AND released_at IS NULL AND (port<>$2 OR pool<>$3)`, tunnel, moved, r1).Scan(&held); err != nil || held != 0 {
		t.Fatalf("%d claims beside the new number's: %v", held, err)
	}
	unchanged("the flip to managed")
	// A pair that keeps the mode changes no domain.
	if _, err = service.SetEdgePair(ctx, owner, Scope{Kind: "account", ID: owner}, "managed", r2, r1); err != nil {
		t.Fatal(err)
	}
	unchanged("a pair change inside one mode")
}
