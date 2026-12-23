package selfhost

import (
	"context"
	"net/netip"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// The public address of a workspace's own edge follows its server: a new one is taken over once the edge answers there and no longer at
// the old one, whatever address its heartbeat comes from; an edge that answers nowhere is marked until it does.
func TestOwnEdgeAddressFollowsItsServerOnPostgres(t *testing.T) {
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
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	key := "ingress-recheck-test-encryption-key-1"
	owner := "recheck_owner_" + randomIdentity()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(t.Context(), q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$2,'active')`, owner, owner+"@example.test")
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=$1`, owner)
	})
	edge := scopedInstallationFixture(t, store, key, owner, "tunnel")
	const old, next, proxy, old6, next6 = "93.184.216.35", "93.184.216.36", "93.184.216.37", "2606:4700::41", "2606:4700::42"
	set := func(v4, v6 string) {
		t.Helper()
		exec(`UPDATE paperboat.control_tunnel_nodes SET endpoint_host='edge.invalid',state='ready',ready=true,last_heartbeat_at=now()+interval '10 minutes',public_ingress_ipv4=NULLIF($2,'')::inet,
 public_ingress_ipv6=NULLIF($3,'')::inet,public_ingress_verified_at=now(),public_ingress_failed_at=NULL WHERE id=$1`, edge.NodeID, v4, v6)
	}
	reports := func(ip string) {
		t.Helper()
		exec(`UPDATE paperboat.control_tunnel_nodes SET observation=jsonb_build_object('reported_ip',$2::text) WHERE id=$1`, edge.NodeID, ip)
	}
	clock := time.Now()
	var mu sync.Mutex
	answers, probed := map[string]bool{}, 0
	service := New(store, key)
	service.now = func() time.Time { return clock }
	service.probeAddress = func(ip netip.Addr, node string) bool {
		mu.Lock()
		defer mu.Unlock()
		if node != edge.NodeID {
			return true // another test's edge
		}
		probed++
		return answers[ip.String()]
	}
	// pass runs the worker once, after wait, and says how many addresses it probed and what the edge has then.
	pass := func(what string, wait time.Duration, wantProbes int, want string) {
		t.Helper()
		clock, probed = clock.Add(wait), 0
		if err := service.RecheckIngress(t.Context()); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		var got string
		if err := store.SQL().QueryRowContext(t.Context(), `SELECT concat_ws(' ',host(public_ingress_ipv4),host(public_ingress_ipv6),CASE WHEN public_ingress_failed_at IS NOT NULL THEN 'failed' END)
 FROM paperboat.control_tunnel_nodes WHERE id=$1 AND (public_ingress_verified_at IS NOT NULL)=(coalesce(public_ingress_ipv4,public_ingress_ipv6) IS NOT NULL)`, edge.NodeID).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want || probed != wantProbes {
			t.Fatalf("%s: %d probes and %q, want %d and %q", what, probed, got, wantProbes, want)
		}
		// pbh doctor, on the server itself, says the same as the region.
		doctor, err := service.RuntimeReadiness(t.Context(), edge.RuntimeCredential, time.Minute)
		if reachable := got != "" && !strings.HasSuffix(got, "failed"); err != nil || (doctor.PublicIngressVerifiedAt != nil) != reachable {
			t.Fatalf("%s: pbh doctor has the address checked at %v (%v), the region has %q", what, doctor.PublicIngressVerifiedAt, err, got)
		}
	}
	const tick = 15 * time.Second

	set(old, "")
	reports(old)
	answers[old] = true
	pass("the first look", 0, 1, old)
	pass("nothing changed", tick, 0, old)
	reports(proxy)
	pass("a report through a proxy, within a minute of the last check", tick, 0, old)
	pass("a report through a proxy", time.Minute, 2, old)
	pass("the same proxy again", time.Minute, 0, old)
	answers[proxy] = true
	pass("a second line that answers too, at the slow check", ingressRecheckEvery, 2, old)
	answers = map[string]bool{next: true}
	reports(next)
	pass("the server moved", tick*4, 2, next)

	answers = map[string]bool{}
	reports(old)
	pass("one failure", time.Minute, 2, next)
	pass("two failures", time.Minute, 2, next)
	pass("three failures", time.Minute, 2, next+" failed")
	pass("still nothing, not before a minute", tick, 0, next+" failed")
	answers[next] = true
	pass("it answers again", time.Minute, 2, next)

	// IPv6 beside IPv4.
	set(old, "")
	answers = map[string]bool{old: true, next6: true}
	reports(next6)
	pass("an IPv4 edge that reports over IPv6", time.Minute, 2, old)
	set(old, old6)
	answers = map[string]bool{old: true, next6: true}
	reports(old)
	pass("its IPv6 address is gone", ingressRecheckEvery, 2, old+" "+old6)
	pass("still gone", time.Minute, 2, old+" "+old6)
	pass("gone for good", time.Minute, 2, old)
	set(old, old6)
	reports(next6)
	pass("its IPv6 address changed", ingressRecheckEvery, 3, old+" "+next6)

	// Its relay is dialed by name while it answers there, and at an address only when it does not; its machines hear of each change.
	edge = scopedInstallationFixture(t, store, key, owner, "relay")
	exec(`UPDATE paperboat.control_tunnel_nodes SET endpoint_host=$2,endpoint_tcp_port=8443,state='ready',ready=true,last_heartbeat_at=now()+interval '10 minutes' WHERE id=$1`, edge.NodeID, old)
	news := func() (n int) {
		t.Helper()
		if err := store.SQL().QueryRowContext(t.Context(), `SELECT count(*) FROM paperboat.account_topic_bumps WHERE account_id=$1 AND topic='peer_network'`, owner).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	told := func(what string, before int, want bool) {
		t.Helper()
		if got := news() != before; got != want {
			t.Fatalf("%s: machines told %v, want %v", what, got, want)
		}
	}
	answers = map[string]bool{old: true, proxy: true}
	reports(proxy)
	before := news()
	pass("a relay that answers at its name", 0, 2, "")
	told("it answers at its name", before, false)
	answers = map[string]bool{next: true}
	reports(next)
	pass("a relay that moved", time.Minute, 2, next)
	told("it moved", before, true)
	answers = map[string]bool{}
	before = news()
	pass("a relay, one failure", ingressRecheckEvery, 2, next)
	pass("a relay, two failures", time.Minute, 2, next)
	told("a short break", before, false)
	pass("a relay that answers nowhere", time.Minute, 2, "")
	told("it answers nowhere", before, true)
	answers = map[string]bool{next: true}
	pass("a relay that is back", time.Minute, 2, next)
	answers = map[string]bool{old: true, next: true}
	pass("its name leads to it again", ingressRecheckEvery, 2, "")
	exec(`UPDATE paperboat.control_tunnel_nodes SET endpoint_host='192.168.1.10' WHERE id=$1`, edge.NodeID)
	pass("a relay whose name is for its own network", ingressRecheckEvery, 0, "")
	exec(`UPDATE paperboat.control_tunnel_nodes SET endpoint_host='relay.invalid' WHERE id=$1`, edge.NodeID)
	pass("a relay whose name only its own network may know", ingressRecheckEvery, 0, "")
}
