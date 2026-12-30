package tunnelstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// A host runtime that restarts (an update) must find its background temporary tunnel still active: the
// owner grace for a host-owned temporary tunnel with a user deadline is longer than for a foreground one.
func TestBackgroundLeaseKeepsItsURLThroughALongerOwnerGraceOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run the tunnel lease PostgreSQL test")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	database, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := db.Migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	store, err := New(database)
	if err != nil {
		t.Fatal(err)
	}
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	accountID := "usr_bg_" + suffix
	if _, err := database.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id, workos_subject, primary_email, status) VALUES ($1, $2, $3, 'active')`, accountID, "workos_bg_"+suffix, "bg-"+suffix+"@example.test"); err != nil {
		t.Fatal(err)
	}
	machine := "machine_bg_" + suffix
	if _, err := database.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,online,configured_capabilities,updated_at) VALUES ($1,$2,$3,'linux','amd64','/workspace','online',true,ARRAY['tunnel_host']::text[],now()-interval '1 hour')`, machine, accountID, "env_"+machine); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = database.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.user_machines WHERE id=$1`, machine)
	}()
	now := time.Now().UTC().Truncate(time.Microsecond)
	drainDueTunnelLeases(t, ctx, store, ReconcileTunnelLeasesV1Input{Now: now, OwnerGrace: 30 * time.Second, BackgroundOwnerGrace: 5 * time.Minute})
	create := func(name, kind string, userDeadline *time.Time) TunnelLeaseRecord {
		hash := sha256.Sum256([]byte(name + suffix))
		input := CreateTunnelLeaseV1Input{
			OperationID: "op_" + name + suffix, LeaseID: "prv_" + name + suffix, AuditEventID: "aud_" + name + suffix,
			AccountID: accountID, ActorID: accountID, ActorType: "user", OwnerMachineID: machine, OwnerSessionID: "session_" + name + suffix, OwnerSessionKind: kind,
			TargetScheme: "http", TargetAddress: "127.0.0.1:3000", AccessMode: "public", Endpoint: "https://" + name + suffix + ".tunnel.example.test", LeaseDeadline: now.Add(time.Hour),
			RequestHash: hash[:], IdempotencyKey: name + suffix, CorrelationID: "cor_" + name + suffix, RequestID: "req_" + name + suffix, SourceMachineID: machine, Now: now,
		}
		if userDeadline != nil {
			input.UserDeadline = sql.NullTime{Time: *userDeadline, Valid: true}
			input.LeaseDeadline = *userDeadline
		}
		created, err := store.CreateTunnelLeaseV1(ctx, input)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.SQL().ExecContext(ctx, `UPDATE paperboat.tunnel_leases SET last_renewed_at=$2 WHERE tunnel_id=$1`, created.Lease.ID, now.Add(-2*time.Minute)); err != nil {
			t.Fatal(err)
		}
		return created.Lease
	}
	deadline := now.Add(30 * time.Minute)
	foreground := create("foreground", "foreground", nil)
	background := create("background", "local_lease", &deadline)
	stale := create("stale", "local_lease", &deadline)
	// A foreground owner that is online is judged on the long grace too (its machine may only be asleep).
	if _, err := database.SQL().ExecContext(ctx, `UPDATE paperboat.tunnel_leases SET last_renewed_at=$2 WHERE tunnel_id=$1`, foreground.ID, now.Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.SQL().ExecContext(ctx, `UPDATE paperboat.tunnel_leases SET last_renewed_at=$2 WHERE tunnel_id=$1`, stale.ID, now.Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	result, err := store.ReconcileTunnelLeasesV1(ctx, ReconcileTunnelLeasesV1Input{
		ActorID: accountID, ActorType: "system", CorrelationID: "cor_bg_reconcile_" + suffix, RequestID: "req_bg_reconcile_" + suffix,
		Now: now, OwnerGrace: 30 * time.Second, BackgroundOwnerGrace: 5 * time.Minute, Limit: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	lost := map[string]bool{}
	for _, record := range result.OwnerLost {
		lost[record.ID] = true
	}
	if !lost[foreground.ID] {
		t.Fatal("a foreground temporary tunnel whose online owner stopped renewing 10 minutes ago stayed active")
	}
	if lost[background.ID] {
		t.Fatal("a background temporary tunnel was lost 2 minutes after its host stopped, inside the longer background grace")
	}
	if !lost[stale.ID] {
		t.Fatal("a background temporary tunnel whose host never came back was not released after the background grace")
	}
	// Its name is free with it; the others keep theirs.
	for id, want := range map[string]int{stale.ID: 0, foreground.ID: 0, background.ID: 1} {
		var names int
		if err := database.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.managed_hostnames WHERE resource_kind='tunnel' AND resource_id=$1`, id).Scan(&names); err != nil || names != want {
			t.Errorf("%s holds %d names, %v; want %d", id, names, err, want)
		}
	}
}
