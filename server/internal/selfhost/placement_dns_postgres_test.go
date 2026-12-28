package selfhost

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
)

func TestPlacementDNSCreationAndResetOnPostgres(t *testing.T) {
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
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	suffix := randomIdentity()
	owner := "dns_owner_" + suffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$2,'active')`, owner, owner+"@example.test")
	installation := scopedInstallationFixture(t, store, "dns-placement-test-key", owner, "tunnel")
	// A serving edge node: its verified public ingress is the self-hosted DNS target the pool publishes
	// (publicationdns.Target), and publication_edge_nodes needs it ready with a fresh heartbeat.
	exec(`UPDATE paperboat.control_tunnel_nodes SET endpoint_host='93.184.216.35',state='ready',ready=true,last_heartbeat_at=now(),registry_expires_at=now()+interval '1 hour',public_ingress_verified_at=now(),public_ingress_ipv4='93.184.216.35' WHERE id=$1`, installation.NodeID)
	service := New(store, "dns-placement-test-key")
	// A placement on an installation needs a self-hosted-only workspace pool; a
	// managed placement needs a managed-only pool (placement.go SetPlacement).
	setPool := func(policy Policy) {
		t.Helper()
		if _, err := service.SetPool(ctx, owner, "tunnel", policy); err != nil {
			t.Fatal(err)
		}
	}
	selfHosted := Policy{Mode: "self-hosted-only", InstallationIDs: []string{installation.InstallationID}}
	managed := Policy{Mode: "managed-only"}
	t.Cleanup(func() {

		for _, item := range []struct{ query, id string }{
			{`DELETE FROM paperboat.selfhost_placements WHERE installation_id=$1`, installation.InstallationID},
			{`DELETE FROM paperboat.tunnels WHERE account_id=$1`, owner},
			{`DELETE FROM paperboat.operations WHERE account_id=$1`, owner},
			{`DELETE FROM paperboat.selfhost_installations WHERE id=$1`, installation.InstallationID},
			{`DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, installation.NodeID},
			{`DELETE FROM paperboat.users WHERE id=$1`, owner},
		} {
			if _, err := store.SQL().ExecContext(context.Background(), item.query, item.id); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}

	})
	tunnelRepo, err := tunnelv1.NewRepository(store)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"leased", "lasting"} {
		id := "dns_" + kind + "_" + suffix
		route := "rte_" + id + "_default"
		endpointID := testutil.EndpointID(id)
		stable := testutil.EndpointLabel(endpointID) + ".example.test"
		// A mode change is refused while the owner has live publications, so the pool moves before the
		// resource exists and the resource is stopped before the pool moves back (ErrLiveEdgeModeChange).
		setPool(selfHosted)
		if kind == "leased" {
			testutil.LeasedTunnel{ID: id, Host: stable, Account: owner, Machine: testutil.PublicationMachine(t, store.SQL(), owner)}.Insert(t, store.SQL())
		} else {
			exec(`INSERT INTO paperboat.tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,$1,$3,$4,$5,'actor')`, id, owner, endpointID, "https://"+stable, testutil.PublicationMachine(t, store.SQL(), owner))
			exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,created_by_actor_id,updated_by_actor_id) VALUES($1,$2,$1,'http','managed','managed.example.test','http','127.0.0.1:3000','actor','actor')`, route, id)
		}
		domainID := "dns_domain_" + kind + "_" + suffix
		hostname := kind + "." + testutil.EndpointLabel(endpointID) + ".example.test"
		testutil.VerifiedWorkspaceDomain(t, store.SQL(), owner, "", testutil.EndpointLabel(endpointID)+".example.test")
		now := time.Now().UTC()
		hash := sha256.Sum256([]byte(domainID))
		_, err = tunnelRepo.CreateResourceDomain(ctx, tunnelv1.DomainRecord{OperationID: "op_" + domainID, AuditEventID: "aud_" + domainID, AccountID: owner, TunnelID: id, DomainID: domainID, RouteID: route, Hostname: hostname, MatchType: "exact", ChallengeReference: "dns:test", DNSProvider: "generic", CertificateStrategy: "managed", IdempotencyKey: domainID, RequestHash: hash, ActorID: owner, ActorType: "user", CorrelationID: domainID, Now: now})
		if err != nil {
			t.Fatal(err)
		}
		check := func(target, state, typ string, generation int64) {
			t.Helper()
			var actualTarget, actualState, actualType string
			var actualGeneration int64
			if err := store.SQL().QueryRowContext(ctx, `SELECT dns_target,CASE WHEN EXISTS(SELECT 1 FROM paperboat.workspace_domains wd WHERE wd.id=workspace_domain_id AND wd.ownership_state='verified') THEN 'verified' ELSE 'failed' END,expected_records->0->>'type',generation FROM paperboat.tunnel_domains WHERE id=$1`, domainID).Scan(&actualTarget, &actualState, &actualType, &actualGeneration); err != nil || actualTarget != target || actualState != state || actualType != typ || actualGeneration != generation {
				t.Fatalf("%s target=%q state=%q type=%q generation=%d: %v", kind, actualTarget, actualState, actualType, actualGeneration, err)
			}
		}
		// A hostname under a verified workspace domain is verified from creation, and placement moves keep it so.
		check("93.184.216.35", "verified", "A", 1)
		if _, err = service.SetPlacement(ctx, owner, id, &installation.InstallationID); err != nil {
			t.Fatal(err)
		}
		// The domain already targets the installation, so the placement does not reset it.
		check("93.184.216.35", "verified", "A", 1)
		exec(`UPDATE paperboat.tunnel_domains SET conflict_state='quarantined',quarantine_until=now()+interval '1 hour' WHERE id=$1`, domainID)
		if kind == "leased" { // ran out, and not deleted yet
			exec(`UPDATE paperboat.tunnel_leases SET lease_deadline=now() WHERE tunnel_id=$1`, id)
		} else {
			exec(`UPDATE paperboat.tunnels SET desired_state='paused' WHERE id=$1`, id)
		}
		setPool(managed)
		if _, err = service.SetPlacement(ctx, owner, id, nil); err != nil {
			t.Fatal(err)
		}
		check(stable, "verified", "CNAME", 2)
		var quarantineCleared bool
		if err := store.SQL().QueryRowContext(ctx, `SELECT quarantine_until IS NULL FROM paperboat.tunnel_domains WHERE id=$1`, domainID).Scan(&quarantineCleared); err != nil || !quarantineCleared {
			t.Fatal("placement retained quarantine")
		}
		// A certificate write captured at generation 1 must not land after the placement reset (generation 2).
		stale := sql.NullTime{Time: now, Valid: true}
		_, err = store.Queries().ApplyTunnelDomainCertificateObservationV1(ctx, dbsqlc.ApplyTunnelDomainCertificateObservationV1Params{
			CertificateState: "ready", CaaState: "ready", Now: stale, DomainID: domainID, ExpectedGeneration: 1})
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("stale certificate write crossed the generation fence: %v", err)
		}
		setPool(selfHosted)
		if _, err = service.SetPlacement(ctx, owner, id, &installation.InstallationID); err != nil {
			t.Fatal(err)
		}
		check("93.184.216.35", "verified", "A", 3)
		// Repeating the same placement on the verified domain changes nothing: the target is unchanged.
		if _, err = service.SetPlacement(ctx, owner, id, &installation.InstallationID); err != nil {
			t.Fatal(err)
		}
		check("93.184.216.35", "verified", "A", 3)
		var serverName string
		if err := store.SQL().QueryRowContext(ctx, `SELECT name FROM paperboat.selfhost_installations WHERE id=$1`, installation.InstallationID).Scan(&serverName); err != nil {
			t.Fatal(err)
		}
		rows, err := store.SQL().QueryContext(ctx, `SELECT actor_type,coalesce(actor_user_id,''),result,resource_type,coalesce(changes::text,'[]')
 FROM paperboat.audit_events WHERE event_type='tunnel.server_changed' AND resource_id=$1 ORDER BY cursor_sequence`, id)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []audit.Change
		for rows.Next() {
			var actorType, actorID, result, resourceType, rawChanges string
			if err := rows.Scan(&actorType, &actorID, &result, &resourceType, &rawChanges); err != nil {
				t.Fatal(err)
			}
			var changes []audit.Change
			if err := json.Unmarshal([]byte(rawChanges), &changes); err != nil {
				t.Fatal(err)
			}
			if actorType != "user" || actorID != owner || result != "success" || resourceType != "tunnel" || len(changes) != 1 {
				t.Fatalf("tunnel.server_changed = actor_type=%q actor_user_id=%q result=%q resource_type=%q changes=%+v", actorType, actorID, result, resourceType, changes)
			}
			got = append(got, changes[0])
		}
		// Switching the pool to managed removes the placement itself (recorded as server.pool_changed), so only the two
		// explicit placements write tunnel.server_changed.
		want := []audit.Change{
			{Field: "server", Before: "", After: serverName},
			{Field: "server", Before: "", After: serverName},
		}
		if rows.Err() != nil || fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
			t.Fatalf("%s tunnel.server_changed = %+v, want %+v (%v)", kind, got, want, rows.Err())
		}
	}
}
