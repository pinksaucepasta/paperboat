package tunnelcert

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Somebody uses another account's node with a certificate of their own. As long as they do it stays there; once they stop it is
// taken off, though it is still in use elsewhere, and it can be put there again when they come back.
func TestACertificateLeavesTheNodeItsAccountStoppedUsing(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run the certificate removal on PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	database, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(context.Background(), database); err != nil {
		t.Fatal(err)
	}
	fixture := sqlCertificateFixture{suffix: strconv.FormatInt(time.Now().UnixNano(), 10)}
	fixture.insert(t, database)
	owner, server := "usr_owner_"+fixture.suffix, "srv_"+fixture.suffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.SQL().ExecContext(context.Background(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		exec(`DELETE FROM paperboat.selfhost_installations WHERE server_id=$1`, server)
		exec(`DELETE FROM paperboat.selfhost_servers WHERE server_id=$1`, server)
		removeCertificateFixture(database, fixture)
		exec(`DELETE FROM paperboat.users WHERE id=$1`, owner)
	})
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, owner)
	exec(`INSERT INTO paperboat.selfhost_servers(server_id,scope_kind,scope_id,slug,name,region,address) VALUES($1,'account',$2,'shared','shared','home','192.0.2.1')`, server, owner)
	exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,server_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
 VALUES($1,$1,$2,decode(repeat(md5($1),2),'hex'),decode(repeat(md5($1||'r'),2),'hex'),'\x00','shared','tunnel','account',$3,$1,true)`, fixture.edgeID, server, owner)
	exec(`INSERT INTO paperboat.selfhost_server_accounts(server_id,scope_kind,scope_id,region,slug) VALUES($1,'account',$2,'home','home-1')`, server, fixture.accountID)

	store, err := NewSQLStore(database)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	certificate := fixture.certificate(1, now)
	certificate.TargetKind, certificate.RouteID = TargetDurableRoute, fixture.routeID
	if err := store.PutStaged(ctx, certificate); err != nil {
		t.Fatal(err)
	}
	onNode := func() {
		t.Helper()
		if _, err := database.Queries().StageTunnelCertificateEdgeV1(ctx, stageParams(certificate, fixture, now)); err != nil {
			t.Fatalf("put the certificate on the node: %v", err)
		}
	}
	onNode()
	exec(`UPDATE paperboat.tunnel_certificate_records SET state='active' WHERE id=$1`, certificate.ID)
	exec(`UPDATE paperboat.tunnel_certificate_edge_distributions SET state='active' WHERE certificate_id=$1`, certificate.ID)

	transport := newCleanupAcceptanceTransport()
	distributor, err := NewSQLDistributor(database, transport)
	if err != nil {
		t.Fatal(err)
	}
	clean := func() int {
		t.Helper()
		exec(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now() WHERE id=$1`, fixture.edgeID)
		if _, err := distributor.ReconcileCertificateDistributionCleanup(ctx, 100); err != nil {
			t.Fatal(err)
		}
		return len(transport.revokedActions())
	}
	if n := clean(); n != 0 {
		t.Fatalf("taken off %d times while its account uses the node", n)
	}
	// The edge restarts, so a new process has it from its disk, and the account leaves.
	epoch := "epoch_restarted_" + fixture.suffix
	exec(`UPDATE paperboat.control_tunnel_nodes SET process_epoch=$2 WHERE id=$1`, fixture.edgeID, epoch)
	exec(`DELETE FROM paperboat.selfhost_server_accounts WHERE server_id=$1`, server)
	exec(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now()-interval '1 minute' WHERE id=$1`, fixture.edgeID)
	if _, err := distributor.ReconcileCertificateDistributionCleanup(ctx, 100); err != nil || len(transport.revokedActions()) != 0 {
		t.Fatalf("a node that is off was asked: %v %v", transport.revokedActions(), err)
	}
	if n := clean(); n != 1 {
		t.Fatalf("taken off %d times after its account left, want once", n)
	}
	if asked := transport.revokedActions()[0]; asked.epoch != epoch {
		t.Fatalf("asked process %s, want the one that runs now", asked.epoch)
	}
	if n := clean(); n != 1 {
		t.Fatalf("asked the node %d times, want once", n)
	}
	onNode()
	// Renewed while the node was off: the edge still has the one before on its disk.
	exec(`UPDATE paperboat.tunnel_certificate_records SET state='superseded' WHERE id=$1`, certificate.ID)
	if n := clean(); n != 2 {
		t.Fatalf("taken off %d times after it was renewed, want twice", n)
	}
}
