package selfhost

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

// Enrolling an edge into a region is all anybody does for the names of its TCP and UDP tunnels: the first edge that serves
// creates the region's record, each further one adds its address, a down, draining or removed one leaves, the last one
// stays, and the record goes with the region. The same for Paperboat's regions and for a workspace's own.
func TestRegionNamesFollowTheEdgesPostgres(t *testing.T) {
	f := newDrainFixture(t)
	names := &recordedNames{published: map[string][]string{}, reconciled: map[string][]string{}}
	n := &NodeNames{DB: f.store, Domain: "nodes.example.test", Publisher: names, TunnelBaseDomain: "tunnels.example.test", TunnelPublisher: names}
	owner, region, own := f.user("regions"), "rn-"+f.stamp[:8], "rn_own_"+f.stamp[:8]
	node := func(id, kind, scope, region, ip string) {
		f.exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,endpoint_host)
VALUES($1,'default','1.0','epoch','registered',false,now(),$2,$1,ARRAY['edge'],ARRAY['http2'],0,now(),now()+interval '1 hour',$1||'.host.example.test')`, id, region)
		f.exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
VALUES($1,$1,decode(md5($1)||md5($1),'hex'),decode(md5($1)||md5($1),'hex'),'fixture',$1,'tunnel',$2,$3,$1,true)`, id, kind, scope)
		f.exec(`UPDATE paperboat.control_tunnel_nodes SET public_ingress_ipv4=$2::inet WHERE id=$1`, id, ip)
		t.Cleanup(func() {
			f.exec(`DELETE FROM paperboat.selfhost_installations WHERE id=$1`, id)
			f.exec(`DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, id)
		})
	}
	// serve is what the edge's own registration, heartbeat and verified ingress write.
	serve := func(id string) {
		f.exec(`UPDATE paperboat.control_tunnel_nodes SET state='ready',ready=true,drain_deadline=NULL,last_heartbeat_at=now()+interval '10 minutes',public_ingress_verified_at=now() WHERE id=$1`, id)
	}
	policy := func(mode string, ids ...string) {
		f.exec(`INSERT INTO paperboat.selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) VALUES('account',$1,'tunnel',$2,coalesce($3::text[],'{}'))
ON CONFLICT(scope_kind,scope_id,capability) DO UPDATE SET mode=excluded.mode,installation_ids=excluded.installation_ids`, owner, mode, ids)
	}
	t.Cleanup(func() {
		f.exec(`DELETE FROM paperboat.selfhost_pool_policies WHERE scope_id=$1`, owner)
		f.exec(`DELETE FROM paperboat.edge_dns_publications WHERE owner_id LIKE 'tunnel\_region:%'||left($1,8)||'%'`, f.stamp)
		f.exec(`DELETE FROM paperboat.operator_regions WHERE id=$1`, region)
	})
	f.exec(`INSERT INTO paperboat.operator_regions(id,display_name,enabled) VALUES($1,$1,true)`, region)
	var ownLabel string
	if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT paperboat.tunnel_region_label_v1('account',$1,$2,true)`, owner, own).Scan(&ownLabel); err != nil {
		t.Fatal(err)
	}
	managedHost, ownHost := region+".tunnels.example.test", ownLabel+".tunnels.example.test"
	// sync runs the leader's tick, checks what it wrote for host (nil: nothing) and records it as the provider does.
	sync := func(what, host string, want []string) {
		t.Helper()
		clear(names.reconciled)
		if err := n.Sync(t.Context()); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		got, wrote := names.reconciled[host]
		if wrote != (want != nil) || !slices.Equal(got, want) {
			t.Fatalf("%s: %s written=%v as %v, want %v", what, host, wrote, got, want)
		}
		if !wrote {
			return
		}
		desired, _ := json.Marshal(append([]string{}, got...))
		records := `[{"id":"r1"}]`
		if len(got) == 0 {
			records = `[]`
		}
		label := region
		if host == ownHost {
			label = ownLabel
		}
		f.exec(`INSERT INTO paperboat.edge_dns_publications(hostname,owner_id,resource_generation,readiness_version,observed_at,publication_generation,desired_addresses,provider_records,state,created_at,updated_at)
VALUES($1,$2,1,'test',now(),1,$3::jsonb,$4::jsonb,'verified',now(),now()) ON CONFLICT(hostname) DO UPDATE SET desired_addresses=excluded.desired_addresses,provider_records=excluded.provider_records`, host, regionNameOwner+label, string(desired), records)
	}
	for _, c := range []struct {
		name, host, kind, scope, region string
		choose                          func(ids ...string)
		remove                          func()
	}{
		{"managed", managedHost, "global", "global", region, func(...string) {}, func() {
			f.exec(`DELETE FROM paperboat.selfhost_installations WHERE node_id LIKE 'rn_managed_%'||$1`, f.stamp)
			f.exec(`DELETE FROM paperboat.operator_regions WHERE id=$1`, region)
		}},
		{"own", ownHost, "account", owner, own, func(ids ...string) { policy("self-hosted-only", ids...) }, func() { policy("managed-only") }},
	} {
		first, second := "rn_"+c.name+"_1_"+f.stamp, "rn_"+c.name+"_2_"+f.stamp
		sync(c.name+": a region without an edge", c.host, nil)
		node(first, c.kind, c.scope, c.region, "192.0.2.10")
		c.choose(first)
		sync(c.name+": enrolled, not ready", c.host, nil)
		serve(first)
		sync(c.name+": the first edge serves", c.host, []string{"192.0.2.10"})
		sync(c.name+": nothing changed", c.host, nil)
		node(second, c.kind, c.scope, c.region, "192.0.2.11")
		c.choose(first, second)
		serve(second)
		sync(c.name+": a second edge", c.host, []string{"192.0.2.10", "192.0.2.11"})
		f.exec(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now()-interval '20 seconds' WHERE id=$1`, first)
		sync(c.name+": the first is down", c.host, []string{"192.0.2.11"})
		serve(first)
		sync(c.name+": and back", c.host, []string{"192.0.2.10", "192.0.2.11"})
		f.exec(`UPDATE paperboat.control_tunnel_nodes SET state='draining',ready=false,drain_deadline=now()+interval '1 hour' WHERE id=$1`, second)
		sync(c.name+": the second drains", c.host, []string{"192.0.2.10"})
		f.exec(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now()-interval '20 seconds' WHERE id=$1`, first)
		sync(c.name+": no edge serves: the last one stays", c.host, nil)
		serve(second)
		f.exec(`UPDATE paperboat.selfhost_installations SET state='removed' WHERE id=$1`, first)
		serve(first)
		sync(c.name+": the first was removed", c.host, []string{"192.0.2.11"})
		c.remove()
		pool := c.region
		if c.kind != "global" {
			pool = c.kind + ":" + c.scope + ":" + c.region
		}
		f.exec(`INSERT INTO paperboat.tunnel_public_ports(port,pool,tunnel_id,owner,released_at) VALUES(28502,$1,'tun_gone_'||$2,'account:'||$2,now())`, pool, owner)
		sync(c.name+": the region is gone, a number is still held", c.host, nil)
		f.exec(`DELETE FROM paperboat.tunnel_public_ports WHERE tunnel_id='tun_gone_'||$1`, owner)
		sync(c.name+": the region is gone", c.host, []string{})
	}
	owners, err := f.store.Queries().ListEdgeDNSPublicationResourcesV1(t.Context(), dbsqlc.ListEdgeDNSPublicationResourcesV1Params{AfterID: "tunnel_region", BatchSize: 1000})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range owners {
		if o.ID == regionNameOwner+region || o.ID == regionNameOwner+ownLabel {
			t.Fatal("the edge DNS withdrawal loop would withdraw a region's name")
		}
	}
}

// A custom domain on a public TCP port names the region the tunnel comes in on, also after the tunnel got another one.
func TestPortDomainsFollowTheTunnelsRegionPostgres(t *testing.T) {
	f := newDrainFixture(t)
	owner, region := f.user("portdomain"), "pd-"+f.stamp[:8]
	machine, tunnel, domain := "mch_"+owner, "tun_"+owner, "dom_"+owner
	t.Cleanup(func() {
		f.exec(`DELETE FROM paperboat.tunnel_domains WHERE id=$1`, domain)
		f.exec(`DELETE FROM paperboat.workspace_domains WHERE account_id=$1`, owner)
		f.exec(`DELETE FROM paperboat.tunnel_routes WHERE tunnel_id=$1`, tunnel)
		f.exec(`DELETE FROM paperboat.tunnels WHERE id=$1`, tunnel)
		f.exec(`DELETE FROM paperboat.tunnel_public_ports WHERE tunnel_id=$1`, tunnel)
		f.exec(`DELETE FROM paperboat.user_machines WHERE id=$1`, machine)
		f.exec(`DELETE FROM paperboat.operator_regions WHERE id=$1`, region)
	})
	f.exec(`INSERT INTO paperboat.operator_regions(id,display_name,enabled) VALUES($1,$1,true)`, region)
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,public_identity_key) VALUES($1,$2,'env_'||$2,'linux','amd64','/workspace','online','occupied',repeat('A',43))`, machine, owner)
	f.exec(`INSERT INTO paperboat.tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,desired_state,entry_region)
 SELECT $1,$2,'play','endpoint_'||x.u,'https://'||x.u||'.tunnels.example.test',$3,$2,'paused',$4 FROM (SELECT gen_random_uuid()::text AS u) x`, tunnel, owner, machine, region)
	f.exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,preserve_host,created_by_actor_id,updated_by_actor_id,public_tcp_listener_id,public_tcp_port)
 VALUES($1,$1,'game','tcp','managed','play.example.test','tcp','127.0.0.1:9000',false,'t','t',$1,28501)`, tunnel)
	wsd := "wsd_" + f.stamp[:8]
	host := "play-" + f.stamp[:8] + ".example.net"
	f.exec(`INSERT INTO paperboat.workspace_domains(id,account_id,hostname,challenge_reference,ownership_state,created_by_actor_id) VALUES($1,$2,$3,'x','verified',$2)`, wsd, owner, host)
	f.exec(`INSERT INTO paperboat.tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_state,caa_state,conflict_state,workspace_domain_id)
 VALUES($1,$2,$3,$3,$4,'exact',$1,'before.tunnels.example.test','none','not_applicable','ready','clear',$5)`, domain, owner, tunnel, host, wsd)
	n := &NodeNames{DB: f.store}
	if err := n.syncPortDomains(t.Context()); err != nil {
		t.Fatal(err)
	}
	var target, records string
	if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT dns_target,expected_records::text FROM paperboat.tunnel_domains WHERE id=$1`, domain).Scan(&target, &records); err != nil {
		t.Fatal(err)
	}
	if want := region + ".tunnels.example.test"; target != want || !strings.Contains(records, want) {
		t.Fatalf("the domain points at %q with records %s, want %q", target, records, want)
	}
}
