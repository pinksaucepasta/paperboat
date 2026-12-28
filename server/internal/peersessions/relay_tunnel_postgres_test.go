package peersessions

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
)

// A relay that shares its Paperboat node with an edge carries, in the signed regional candidates, the HTTPS tunnel
// through that edge's published carrier-tunnel name; a relay-only node carries none.
func TestRegionalCandidatesSignRelayTunnelURLPostgres(t *testing.T) {
	f := newRelayLoadFixture(t)
	region, label := "tun_"+f.suffix, "tunrelay-"+f.suffix[len(f.suffix)-9:]
	shared, alone, edge := "tun_shared_"+f.suffix, "tun_alone_"+f.suffix, "tun_edge_"+f.suffix
	f.add(shared, region, nil)
	f.add(alone, region, nil)
	f.add(edge, region+"_edge", nil) // a row on the same host; its region keeps it out of the relay list read below
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(context.Background(), query, args...); err != nil {
			t.Fatalf("%v: %s", err, query)
		}
	}
	// A global installation makes a node managed: it serves in an enabled operator region.
	exec(`INSERT INTO paperboat.operator_regions(id,display_name,enabled) VALUES($1,$1,true)`, region)
	t.Cleanup(func() { exec(`DELETE FROM paperboat.operator_regions WHERE id=$1`, region) })
	exec(`UPDATE paperboat.control_tunnel_nodes SET tls_spki_sha256=decode(repeat('ab',32),'hex'),endpoint_host=$2 WHERE id IN ($1,$3)`, shared, label+".nodes.example.test", edge)
	exec(`UPDATE paperboat.control_tunnel_nodes SET tls_spki_sha256=decode(repeat('ab',32),'hex'),endpoint_host=$2 WHERE id=$1`, alone, label+"x.nodes.example.test")
	for _, i := range []struct{ id, key, capability string }{{shared, shared, "relay"}, {edge, shared, "tunnel"}, {alone, alone, "relay"}} {
		exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
VALUES($1,$1,decode(md5($2)||md5($2),'hex'),decode(md5($1)||md5($1),'hex'),'fixture',$1,$3,'global','global',$1,true)`, i.id, i.key, i.capability)
		t.Cleanup(func() { exec(`DELETE FROM paperboat.selfhost_installations WHERE id=$1`, i.id) })
	}
	host, err := carriertunnel.Host(label, "runtime.example.test")
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO paperboat.edge_dns_publications(hostname,owner_id,resource_generation,readiness_version,observed_at,publication_generation,desired_addresses,state,created_at,updated_at)
VALUES($1,$2,1,'test',now(),1,'["192.0.2.20"]','verified',now(),now())`, host, "selfhost_node_tunnel:"+label)
	t.Cleanup(func() { exec(`DELETE FROM paperboat.edge_dns_publications WHERE hostname=$1`, host) })
	allOwn := false // whether every signed relay counts as the account's own
	signedTunnels := func() map[string]string {
		t.Helper()
		f.service.nodes.mu.Lock()
		delete(f.service.nodes.entries, f.account+"\x00") // relayNodes caches per account and team
		f.service.nodes.mu.Unlock()
		rows, err := f.service.relayNodes(context.Background(), f.service.store.SQL(), f.account, "", f.now)
		if err != nil {
			t.Fatal(err)
		}
		var mine []relayNodeRow
		for _, r := range rows {
			if r.region == region {
				mine = append(mine, r)
			}
		}
		signed, err := f.service.regionalCandidates(mine, f.account, "endpoint_"+f.suffix, 1, f.now)
		if err != nil {
			t.Fatal(err)
		}
		parts := strings.Split(signed, ".")
		payload, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil || len(parts) != 3 {
			t.Fatalf("signed candidates %q: %v", signed, err)
		}
		var claims peernetwork.RegionalCandidates
		if err = peernetwork.DecodeSigned(payload, &claims); err != nil || claims.Check(f.now) != nil {
			t.Fatalf("decode %v, check %v", err, claims.Check(f.now))
		}
		got := map[string]string{}
		allOwn = true
		for _, n := range claims.Nodes {
			allOwn = allOwn && n.SelfHosted()
			got[n.NodeID] = n.TunnelURL
		}
		return got
	}
	want, _ := carriertunnel.URL(host, carriertunnel.TargetRelay)
	if got := signedTunnels(); len(got) != 2 || got[shared] != want || got[alone] != "" {
		t.Fatalf("signed tunnel URLs %v, want %s for %s only", got, want, shared)
	}
	// Without a pin the inner TLS would trust the system roots, which an inspecting proxy satisfies: no tunnel.
	exec(`UPDATE paperboat.control_tunnel_nodes SET tls_spki_sha256=NULL WHERE id=$1`, shared)
	if got := signedTunnels(); got[shared] != "" {
		t.Fatalf("an unpinned relay was signed a tunnel URL: %v", got)
	}
	if allOwn {
		t.Fatal("a managed relay was announced as the account's own")
	}
	// Where the relays are the server owner's own, an Unlimited transfer may cross every one.
	f.service.UseOwnRelays()
	if signedTunnels(); !allOwn {
		t.Fatal("a relay of a server with its own accounts was announced as managed")
	}
}
