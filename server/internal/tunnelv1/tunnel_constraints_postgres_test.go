package tunnelv1

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

// What the database itself holds for a tunnel: one winner per operation key, names used once, and configuration and
// audit rows that never change.
func TestTunnelConstraintsOnPostgres(t *testing.T) {
	f := newTunnelPostgresFixture(t)
	ctx := context.Background()
	account, host := f.accounts[0], "mch_tunnel_primary_"+f.suffix
	t.Cleanup(grantProPlan(t, f.database, account))
	record := func(id, name, key string) CreateRecord {
		endpointID := testutil.EndpointID("constraints:" + id)
		return CreateRecord{
			OperationID: "op_" + id, TunnelID: id, StableEndpointID: endpointID,
			StableEndpoint: "https://" + testutil.EndpointLabel(endpointID) + ".tunnels.example.test",
			AccountID:      account, Name: name, AccessMode: AccessPublic, Origin: OriginRequest{Scheme: "http", Address: "127.0.0.1:3000"},
			IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)), ActorID: account, AuditActorID: host, ActorType: "host",
			HostID: host, RequestID: "req_" + id, CorrelationID: "corr_" + id, SourceMachineID: host, AuditEventID: "aud_" + id,
		}
	}

	var wait sync.WaitGroup
	ids := make([]string, 6)
	failures := make([]error, 6)
	for i := range ids {
		wait.Add(1)
		go func() {
			defer wait.Done()
			input := record("tun_c"+string(rune('a'+i))+"_"+f.suffix, "web-"+f.suffix, "create:"+f.suffix)
			result, err := f.repository.Create(ctx, input)
			ids[i], failures[i] = result.Tunnel.ID, err
		}()
	}
	wait.Wait()
	for i := range ids {
		if failures[i] != nil || ids[i] != ids[0] {
			t.Fatalf("create %d with one key: tunnel %q want %q, %v", i, ids[i], ids[0], failures[i])
		}
	}
	tunnel := ids[0]

	different := record("tun_other_"+f.suffix, "web-"+f.suffix, "create:"+f.suffix)
	different.RequestHash = sha256.Sum256([]byte("different input"))
	if _, err := f.repository.Create(ctx, different); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("one key, two requests: %v", err)
	}
	taken := record("tun_name_"+f.suffix, "web-"+f.suffix, "name:"+f.suffix)
	if _, err := f.repository.Create(ctx, taken); !errors.Is(err, ErrNameConflict) {
		t.Fatalf("a name used twice: %v", err)
	}
	var operations int
	if err := f.database.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.operations WHERE id=$1`, taken.OperationID).Scan(&operations); err != nil || operations != 0 {
		t.Fatalf("a refused create left %d operation rows, %v", operations, err)
	}

	route := func(id, hostname string) RouteRecord {
		testutil.VerifiedWorkspaceDomain(t, f.database.SQL(), account, "", strings.ReplaceAll(hostname, "_", "-"))
		return tunnelRouteInput(f, account, host, tunnel, id+"_"+f.suffix, "api", hostname)
	}
	if _, err := f.repository.CreateResourceRoute(ctx, route("rte_first", "first-"+f.suffix+".example.test")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repository.CreateResourceRoute(ctx, route("rte_second", "second-"+f.suffix+".example.test")); !errors.Is(err, ErrRouteConflict) {
		t.Fatalf("a route name used twice: %v", err)
	}

	for what, statement := range map[string]string{
		"a configuration snapshot": `UPDATE paperboat.tunnel_config_generations SET snapshot='{}' WHERE tunnel_id=$1`,
		"an audit event":           `UPDATE paperboat.audit_events SET outcome='unchanged' WHERE resource_id=$1`,
	} {
		if changed, err := f.database.SQL().ExecContext(ctx, statement, tunnel); err == nil {
			rows, _ := changed.RowsAffected()
			t.Errorf("%s was changed (%d rows)", what, rows)
		}
	}
	var credentials int
	if err := f.database.SQL().QueryRowContext(ctx, `
SELECT count(*) FROM information_schema.columns
WHERE table_schema='paperboat'
  AND table_name IN ('tunnels','tunnel_routes','tunnel_domains','tunnel_leases','tunnel_config_generations','operations')
  AND (column_name LIKE '%private_key%' OR column_name LIKE '%password%' OR column_name IN ('token','secret','credential_ciphertext'))`).Scan(&credentials); err != nil || credentials != 0 {
		t.Fatalf("tunnel tables hold %d reusable credential columns, %v", credentials, err)
	}
}
