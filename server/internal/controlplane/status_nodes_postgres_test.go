package controlplane

import (
	"context"
	"crypto/sha256"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Enrolling a managed node adds its status units, and every way out of service (retired, draining, disabled region,
// never ready, self-hosted) removes them again, so the status page needs no hand-kept list.
func TestListStatusNodesFollowsTheManagedInventory(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	database, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	prefix := "zz_statusnodes_" + strings.ReplaceAll(time.Now().UTC().Format("20060102150405.000000"), ".", "") + "_"
	t.Cleanup(func() {
		c := context.Background()
		_, _ = database.SQL().ExecContext(c, `DELETE FROM paperboat.selfhost_installations WHERE node_id LIKE $1`, prefix+"%")
		_, _ = database.SQL().ExecContext(c, `DELETE FROM paperboat.control_tunnel_nodes WHERE id LIKE $1`, prefix+"%")
		_, _ = database.SQL().ExecContext(c, `DELETE FROM paperboat.operator_regions WHERE id LIKE $1`, prefix+"%")
	})
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.operator_regions(id,display_name,enabled) VALUES($1,'Frankfurt',true),($2,'Off',false)`, prefix+"eu", prefix+"off")
	add := func(suffix, region, state, scope string, roles ...string) string {
		id := prefix + suffix
		exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,endpoint_host,endpoint_tcp_port,site)
VALUES($1,'default','1.0','epoch',$2,$2='ready',now(),$3,'domain',$4::text[],ARRAY['derp_quic']::text[],0,now(),now()+interval '1 hour',$5,443,$6)`, id, state, region, "{"+strings.Join(roles, ",")+"}", suffix+".node.example.test", "site-"+suffix)
		h := sha256.Sum256([]byte(id))
		exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete) VALUES($1,$1,decode(md5($1)||md5($1),'hex'),$2,'encrypted','fixture','relay',$3,$3,$1,true)`, id, h[:], scope)
		return id
	}
	service := NewEdgeService(database, "unused")
	list := func() []string {
		t.Helper()
		nodes, err := service.ListStatusNodes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, n := range nodes {
			if strings.HasPrefix(n.ID, prefix) {
				got = append(got, strings.TrimPrefix(n.ID, prefix)+"/"+n.Role)
			}
		}
		return got
	}
	if got := list(); len(got) != 0 {
		t.Fatalf("before enrolment: %v", got)
	}
	add("both", prefix+"eu", "ready", "global", "edge", "relay")
	add("down", prefix+"eu", "offline", "global", "relay")  // missed its heartbeat: stays listed, reads red
	add("new", prefix+"eu", "registered", "global", "edge") // not ready yet
	add("off", prefix+"off", "ready", "global", "edge")     // disabled region
	add("mine", prefix+"eu", "ready", "account", "relay")   // self-hosted, not Paperboat's
	add("noep", prefix+"eu", "ready", "global", "relay")    // no endpoint yet: nothing to check, and it must not break the list
	exec(`UPDATE paperboat.control_tunnel_nodes SET endpoint_host=NULL, endpoint_tcp_port=NULL, endpoint_quic_port=NULL WHERE id=$1`, prefix+"noep")
	if got, want := list(), []string{"both/edge", "both/relay", "down/relay"}; !slices.Equal(got, want) {
		t.Fatalf("after enrolment: %v, want %v", got, want)
	}
	nodes, _ := service.ListStatusNodes(ctx)
	for _, n := range nodes {
		if n.ID == prefix+"both" && n.Role == "edge" && (n.Region != prefix+"eu" || n.RegionName != "Frankfurt" || n.Site != "site-both" || n.Host != "both.node.example.test" || n.TCPPort != 443) {
			t.Fatalf("fields: %+v", n)
		}
	}
	exec(`UPDATE paperboat.control_tunnel_nodes SET state='draining' WHERE id=$1`, prefix+"down")
	exec(`UPDATE paperboat.control_tunnel_nodes SET state='retired' WHERE id=$1`, prefix+"both")
	if got := list(); len(got) != 0 {
		t.Fatalf("after removal: %v", got)
	}
}
