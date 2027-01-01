package machinelatency_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/machinelatency"
)

// A machine's measurements are listed as the best RTT per region and role, named by the region (its display name for
// Paperboat's), never by node.
func TestNetworkLatencyIsPerRegion(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if e := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); e != nil {
		t.Fatal(e)
	}
	store, e := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	if e = db.Migrate(ctx, store); e != nil {
		t.Fatal(e)
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, machine, environment := "latr-owner-"+suffix, "latr-machine-"+suffix, "latr-env-"+suffix
	r1, r2 := "latr_one_"+suffix, "latr_two_"+suffix
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := store.SQL().ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	t.Cleanup(func() { store.Close() })
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM paperboat.user_machines WHERE id=$1`,
			`DELETE FROM paperboat.control_environments WHERE id=$2`,
			`DELETE FROM paperboat.control_tunnel_nodes WHERE id LIKE $3`,
			`DELETE FROM paperboat.operator_regions WHERE id IN ($4,$5)`,
			`DELETE FROM paperboat.users WHERE id=$6`,
		} {
			_, _ = store.SQL().ExecContext(ctx, strings.NewReplacer("$1", "'"+machine+"'", "$2", "'"+environment+"'", "$3", "'latr-%"+suffix+"'", "$4", "'"+r1+"'", "$5", "'"+r2+"'", "$6", "'"+owner+"'").Replace(q))
		}
	})
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@invalid.test','active')`, owner)
	exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, environment, owner)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$3,'office','linux','amd64','/workspace','online','occupied',true,1)`, machine, owner, environment)
	exec(`INSERT INTO paperboat.operator_regions(id,display_name,enabled) VALUES($1,'Region One',true),($2,'Region Two',true)`, r1, r2)
	for _, node := range []struct {
		id, region, role string
		rtt              int
	}{{"latr-e1-" + suffix, r1, "edge", 30}, {"latr-e2-" + suffix, r1, "edge", 9}, {"latr-e3-" + suffix, r2, "edge", 50}, {"latr-r1-" + suffix, r1, "relay", 20}} {
		exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at)
VALUES($1,'p','v1','epoch_1',$2,'fd-1',ARRAY[$3],ARRAY['http2'],0,now(),now()+interval '1 hour')`, node.id, node.region, node.role)
		exec(`INSERT INTO paperboat.machine_node_latency(machine_id,node_id,role,rtt_ms,measured_at) VALUES($1,$2,$3,$4,now())`, machine, node.id, node.role, node.rtt)
	}
	// The machine's stored placement: primary in region one, backup in region two. Only the edge rows carry it.
	exec(`INSERT INTO paperboat.machine_edge_placements(machine_id,account_id,installation_generation,worker_generation,primary_node_id,primary_process_epoch,secondary_node_id,secondary_process_epoch,observed_at)
VALUES($1,$2,1,1,$3,'epoch_1',$4,'epoch_1',now())`, machine, owner, "latr-e2-"+suffix, "latr-e3-"+suffix)
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.machine_edge_placements WHERE machine_id=$1`, machine)
	})
	items, err := (&machinelatency.Service{DB: store.SQL()}).List(ctx, machine)
	if err != nil {
		t.Fatal(err)
	}
	want := []machinelatency.Item{{Region: r1, Name: "Region One", Role: "edge", RTTMillis: new(9), Placement: "primary"}, {Region: r2, Name: "Region Two", Role: "edge", RTTMillis: new(50), Placement: "backup"}, {Region: r1, Name: "Region One", Role: "relay", RTTMillis: new(20)}}
	if !reflect.DeepEqual(items, want) {
		t.Fatalf("items=%+v, want one per region and role %+v", items, want)
	}
	raw, err := json.Marshal(items)
	if err != nil || strings.Contains(string(raw), "node") || strings.Contains(string(raw), "latr-e") {
		t.Fatalf("latency JSON names a node: %s %v", raw, err)
	}

	// Home relays: a second relay in region one, one in region two without a time, and an own one.
	second, untimed, own := "latr-r1b-"+suffix, "latr-r2-"+suffix, "latr-own-"+suffix
	for node, region := range map[string]string{second: r1, untimed: r2, own: r1} {
		exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at)
VALUES($1,'p','v1','epoch_1',$2,'fd-1',ARRAY['relay'],ARRAY['http2'],0,now(),now()+interval '1 hour')`, node, region)
	}
	exec(`INSERT INTO paperboat.machine_node_latency(machine_id,node_id,role,rtt_ms,measured_at) VALUES($1,$2,'relay',40,now()),($1,$3,'relay',60,now())`, machine, second, own)
	key := sha256.Sum256([]byte("latr-key-" + suffix))
	exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete) VALUES($1,$2,$3,$3,'fixture','latr node','relay','account',$4,$1,true)`, "latr-inst-"+suffix, own, key[:], owner)
	exec(`INSERT INTO paperboat.peer_endpoint_certificates(fingerprint,user_id,endpoint_id,role,generation,serial,certificate,quic_public_key,issued_at,expires_at,key_id,signer_public_key)
VALUES($1,$2,$3,'machine',1,1,decode(repeat('00',200),'hex'),$1,now()-interval '1 minute',now()+interval '1 day','key',$1)`, key[:], owner, machine)
	exec(`INSERT INTO paperboat.peer_network_identities(user_id,endpoint_id,role,machine_id,endpoint_generation,machine_generation,key_generation,wireguard_public_key,quic_certificate_fingerprint,virtual_address,created_at,updated_at)
VALUES($1,$2,'machine',$2,1,1,1,$3,$3,'fd7a:115c:a1e0::'::inet+nextval('paperboat.peer_network_virtual_address_seq'),now(),now())`, owner, machine, key[:])
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.selfhost_installations WHERE id=$1`, "latr-inst-"+suffix)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.peer_network_identities WHERE endpoint_id=$1`, machine)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.peer_endpoint_certificates WHERE endpoint_id=$1`, machine)
	})
	// relays is what the list says of relays, one word per row: region, time, then "own" and "connected".
	relays := func(home string) string {
		t.Helper()
		exec(`UPDATE paperboat.peer_network_identities SET home_relay=$2 WHERE endpoint_id=$1`, machine, home)
		items, err := (&machinelatency.Service{DB: store.SQL()}).List(ctx, machine)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, item := range items {
			if item.Role != "relay" {
				continue
			}
			row := strings.TrimSuffix(item.Region, "_"+suffix) + ":-"
			if item.RTTMillis != nil {
				row = fmt.Sprintf("%s%d", strings.TrimSuffix(row, "-"), *item.RTTMillis)
			}
			if item.SelfHosted {
				row += ":own"
			}
			if item.Connected {
				row += ":connected"
			}
			out = append(out, row)
		}
		return strings.Join(out, " ")
	}
	// The own relay is in the same region as Paperboat's, so they are one row, named as own.
	for _, c := range []struct{ step, home, want string }{
		{"the slower of two relays in a region", second, "latr_one:20:own:connected"},
		{"a region without a time", untimed, "latr_one:20:own latr_two:-:connected"},
		{"an own relay", own, "latr_one:20:own:connected"},
	} {
		if got := relays(c.home); got != c.want {
			t.Fatalf("%s: %q, want %q", c.step, got, c.want)
		}
	}
	exec(`UPDATE paperboat.user_machines SET online=false WHERE id=$1`, machine)
	if got := relays(untimed); got != "latr_one:20:own" {
		t.Fatalf("an offline machine is connected to nothing: %q", got)
	}
}
