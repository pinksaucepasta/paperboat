package previewtunnelstore

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

// A preview's route id (what the console saves a list of viewers against) is listed once an edge serves the route,
// not only after the preview's readiness (ready_at), which waits for every holder and the host's retry
// (india/anvit 2026-12-17 02:40Z).
func TestCurrentPreviewRoutesBeforeReadinessOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	database, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // registered first, so it runs after the row cleanups below
		if err := database.Close(); err != nil {
			t.Errorf("close test database: %v", err)
		}
	})
	if err := db.Migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	store, err := New(database)
	if err != nil {
		t.Fatal(err)
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, lease, machine, node, epoch := "usr_cr_"+suffix, "prv_cr_"+suffix, "mch_cr_"+suffix, "edge-cr-"+suffix, "epoch-cr-"+suffix
	now := time.Now().UTC().Truncate(time.Microsecond)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := database.SQL().ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	t.Cleanup(func() {
		c := context.Background()
		_, _ = database.SQL().ExecContext(c, `DELETE FROM paperboat.endpoints WHERE id=$1`, lease)
		_, _ = database.SQL().ExecContext(c, `DELETE FROM paperboat.preview_leases WHERE id=$1`, lease)
		_, _ = database.SQL().ExecContext(c, `DELETE FROM paperboat.runtime_carrier_attachments WHERE machine_id=$1`, machine)
		_, _ = database.SQL().ExecContext(c, `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, node)
		_, _ = database.SQL().ExecContext(c, `DELETE FROM paperboat.control_environments WHERE id IN (SELECT environment_id FROM paperboat.user_machines WHERE id=$1)`, machine)
		_, _ = database.SQL().ExecContext(c, `DELETE FROM paperboat.user_machines WHERE id=$1`, machine)
		_, _ = database.SQL().ExecContext(c, `DELETE FROM paperboat.users WHERE id=$1`, owner)
	})
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@test.invalid','active')`, owner)
	key := sha256.Sum256([]byte("current-routes-machine-key:" + suffix))
	publicKey := base64.RawURLEncoding.EncodeToString(key[:])
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,public_identity_key,installation_generation,worker_generation,worker_service_scope,connector_state) VALUES($1,$2,$3,'linux','amd64','/workspace','online','occupied',true,$4,1,1,'system','ready')`, machine, owner, "env_cr_"+suffix, publicKey)
	exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,endpoint_host,endpoint_tcp_port,endpoint_quic_port,carrier_endpoint_host,carrier_endpoint_tcp_port,carrier_endpoint_quic_port,carrier_server_spki_sha256,carrier_server_certificate_chain_pem,state,ready,capacity,last_heartbeat_at) VALUES($1,'test','1.0',$2,'edge.example.test',24001,24002,'edge.example.test',25001,25002,'sha256:'||repeat('b',64),'test-public-certificate-chain','ready',true,'{}',$3)`, node, epoch, now)
	exec(`INSERT INTO paperboat.preview_leases(owner_session_kind,id,endpoint,account_id,actor_id,owner_machine_id,owner_session_id,target_scheme,target_address,access_mode,lease_deadline,terminal_state,created_at,last_renewed_at) VALUES('foreground',$1,$2,$3,$3,$4,$5,'http','127.0.0.1:3000','private',$6,'active',$7,$7)`, lease, "https://cr-"+suffix+".preview.example.test", owner, machine, "owner-session-cr-"+suffix, now.Add(time.Hour), now)
	testutil.EnginePreview{Suffix: suffix, Lease: lease, Account: owner, Machine: machine, Node: node, Epoch: epoch, PublicKey: publicKey, Now: now}.Serve(t, exec)
	exec(`UPDATE paperboat.preview_leases SET ready_at=NULL WHERE id=$1`, lease)

	routes, err := store.CurrentPreviewRoutes(ctx, map[string]string{lease: owner})
	if err != nil || routes[lease] != lease {
		t.Fatalf("route of a preview an edge serves, before readiness = %v, %v; want %s", routes, err, lease)
	}
	exec(`UPDATE paperboat.endpoint_edge_assignments SET observed_ready=false WHERE route_id=$1`, lease)
	if routes, err = store.CurrentPreviewRoutes(ctx, map[string]string{lease: owner}); err != nil || len(routes) != 0 {
		t.Fatalf("route of a preview no edge serves = %v, %v; want none", routes, err)
	}
}
