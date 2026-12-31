package tunnelstore

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

// drainDueTunnelLeases reconciles every lease other tests left due at in.Now, so a measured reconcile
// (global, LIMIT before any account filter) cannot be filled by them. Call it before creating the test's own leases.
func drainDueTunnelLeases(t *testing.T, ctx context.Context, store *Store, in ReconcileTunnelLeasesV1Input) {
	t.Helper()
	in.ActorID, in.ActorType, in.Limit = "test", "system", 500
	in.CorrelationID, in.RequestID = "cor_drain_"+t.Name(), "req_drain_"+t.Name()
	for {
		result, err := store.ReconcileTunnelLeasesV1(ctx, in)
		if err != nil {
			t.Fatalf("drain due tunnel leases: %v", err)
		}
		if !result.HasMore {
			return
		}
	}
}

// This test is intentionally opt-in. Run it against the isolated Hetzner
// PostgreSQL database with PAPERBOAT_TEST_DATABASE_DSN; it never starts local
// infrastructure.
func TestTunnelLeaseV1LifecycleOnPostgres(t *testing.T) {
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
	accountID := "usr_tunnel_" + suffix
	if _, err := database.SQL().ExecContext(ctx, `
INSERT INTO paperboat.users (id, workos_subject, primary_email, status)
VALUES ($1, $2, $3, 'active')`, accountID, "workos_tunnel_"+suffix, "tunnel-"+suffix+"@example.test"); err != nil {
		t.Fatal(err)
	}
	// The owners have been online for long: a foreground owner that just came back gets a grace to renew first.
	machineIDs := []string{"machine_" + suffix, "machine_expire_" + suffix, "machine_owner_" + suffix}
	for _, id := range machineIDs {
		if _, err := database.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,online,configured_capabilities,updated_at) VALUES($1,$2,$1,'linux','amd64','/workspace','online',true,ARRAY['tunnel_host']::text[],now()-interval '1 hour')`, id, accountID); err != nil {
			t.Fatal(err)
		}
	}
	defer func() {
		if _, err := database.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.user_machines WHERE id=ANY($1::text[])`, machineIDs); err != nil {
			t.Error(err)
		}
	}()
	now := time.Now().UTC().Truncate(time.Microsecond)
	drainDueTunnelLeases(t, ctx, store, ReconcileTunnelLeasesV1Input{Now: now.Add(10 * time.Second), OwnerGrace: 30 * time.Second})
	requestHash := sha256.Sum256([]byte("tunnel-create:" + suffix))
	createInput := CreateTunnelLeaseV1Input{
		OperationID: "op_tunnel_" + suffix, LeaseID: "prv_tunnel_" + suffix, AuditEventID: "aud_tunnel_" + suffix,
		AccountID: accountID, ActorID: accountID, ActorType: "user", OwnerMachineID: "machine_" + suffix, OwnerSessionID: "session_" + suffix, OwnerSessionKind: "foreground",
		TargetScheme: "http", TargetAddress: "127.0.0.1:3000", AccessMode: "public", Endpoint: "https://" + suffix + ".tunnel.example.test", LeaseDeadline: now.Add(2 * time.Minute),
		RequestHash: requestHash[:], IdempotencyKey: "tunnel-create:" + suffix, CorrelationID: "cor_tunnel_" + suffix,
		RequestID: "req_tunnel_" + suffix, SourceMachineID: "machine_" + suffix, Now: now,
	}
	created, err := store.CreateTunnelLeaseV1(ctx, createInput)
	if err != nil {
		t.Fatal(err)
	}
	if created.Lease.Generation != 1 || created.Operation.State != "running" {
		t.Fatalf("created lease = %#v operation = %#v", created.Lease, created.Operation)
	}
	if created.Lease.OwnerSessionKind != "foreground" {
		t.Fatalf("owner kind=%q", created.Lease.OwnerSessionKind)
	}
	changedKind := createInput
	changedKind.OwnerSessionKind = "local_lease"
	if _, err := store.CreateTunnelLeaseV1(ctx, changedKind); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("owner-kind replay conflict: %v", err)
	}
	for _, query := range []string{
		`UPDATE paperboat.tunnel_leases SET owner_session_kind='local_lease' WHERE tunnel_id=$1`,
		`UPDATE paperboat.tunnel_leases SET owner_session_id='session_changed' WHERE tunnel_id=$1`,
		`UPDATE paperboat.tunnel_leases SET owner_machine_id='machine_changed' WHERE tunnel_id=$1`,
	} {
		if _, err := database.SQL().ExecContext(ctx, query, created.Lease.ID); err == nil {
			t.Fatal("immutable lease owner identity was changed")
		}
	}
	// A renewal moves the deadline and nothing else: no generation, no operation, no audit event.
	renewed, err := store.RenewTunnelLeaseV1(ctx, RenewTunnelLeaseV1Input{AccountID: accountID, ActorID: "machine_" + suffix, TunnelID: created.Lease.ID,
		OwnerMachineID: "machine_" + suffix, OwnerSessionID: "session_" + suffix, LeaseDeadline: now.Add(3 * time.Minute), Now: now.Add(2 * time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if renewed.Lease.Generation != 1 || !renewed.Lease.LeaseDeadline.Equal(now.Add(3*time.Minute)) || !renewed.Lease.LastRenewedAt.After(created.Lease.LastRenewedAt) {
		t.Fatalf("renewed lease = %#v", renewed.Lease)
	}
	if _, err := store.RenewTunnelLeaseV1(ctx, RenewTunnelLeaseV1Input{AccountID: accountID, ActorID: accountID, TunnelID: created.Lease.ID,
		OwnerMachineID: "machine_" + suffix, OwnerSessionID: "session_other", LeaseDeadline: now.Add(4 * time.Minute), Now: now.Add(2 * time.Second)}); !errors.Is(err, ErrGenerationConflict) {
		t.Fatalf("another session's renewal: %v", err)
	}

	stopped, err := store.StopTunnelLeaseV1(ctx, StopTunnelLeaseV1Input{
		OperationID: "op_stop_" + suffix, AuditEventID: "aud_stop_" + suffix, AccountID: accountID, ActorID: accountID, ActorType: "user",
		TunnelID: created.Lease.ID, OwnerMachineID: "machine_" + suffix, OwnerSessionID: "session_" + suffix, ExpectedGeneration: 1, RequestHash: sha256Bytes("tunnel-stop:" + suffix), IdempotencyKey: "tunnel-stop:" + suffix,
		CorrelationID: "cor_stop_" + suffix, RequestID: "req_stop_" + suffix, SourceMachineID: "machine_" + suffix, Now: now.Add(3 * time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	if stopped.Lease.Generation != 2 || stopped.Lease.TerminalState != "stopped" || !stopped.Lease.StoppedAt.Valid {
		t.Fatalf("stopped lease = %#v", stopped.Lease)
	}
	var names int
	if err := database.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.managed_hostnames WHERE resource_kind='tunnel' AND resource_id=$1`, created.Lease.ID).Scan(&names); err != nil || names != 0 {
		t.Fatalf("the stopped tunnel still holds %d names, %v", names, err)
	}
	keyReplay, err := store.StopTunnelLeaseV1(ctx, StopTunnelLeaseV1Input{
		OperationID: "op_stop_key_replay_" + suffix, AuditEventID: "aud_stop_key_replay_" + suffix, AccountID: accountID, ActorID: accountID, ActorType: "user",
		TunnelID: created.Lease.ID, OwnerMachineID: "machine_" + suffix, OwnerSessionID: "session_" + suffix, ExpectedGeneration: 999, RequestHash: sha256Bytes("tunnel-stop:" + suffix), IdempotencyKey: "tunnel-stop:" + suffix,
		CorrelationID: "cor_stop_key_replay_" + suffix, RequestID: "req_stop_key_replay_" + suffix, SourceMachineID: "machine_" + suffix, Now: now.Add(4 * time.Second),
	})
	if err != nil || !keyReplay.Replayed {
		t.Fatalf("same-key stop replay = %#v, %v", keyReplay, err)
	}
	if _, err := store.StopTunnelLeaseV1(ctx, StopTunnelLeaseV1Input{
		OperationID: "op_stop_conflict_" + suffix, AuditEventID: "aud_stop_conflict_" + suffix, AccountID: accountID, ActorID: accountID, ActorType: "user",
		TunnelID: created.Lease.ID, OwnerMachineID: "machine_" + suffix, OwnerSessionID: "session_" + suffix, ExpectedGeneration: 2, RequestHash: sha256Bytes("different-stop:" + suffix), IdempotencyKey: "tunnel-stop:" + suffix,
		CorrelationID: "cor_stop_conflict_" + suffix, RequestID: "req_stop_conflict_" + suffix, SourceMachineID: "machine_" + suffix, Now: now.Add(5 * time.Second),
	}); err != ErrIdempotencyConflict {
		t.Fatalf("same-key stop hash conflict = %v", err)
	}
	replayed, err := store.StopTunnelLeaseV1(ctx, StopTunnelLeaseV1Input{
		OperationID: "op_stop_replay_" + suffix, AuditEventID: "aud_stop_replay_" + suffix, AccountID: accountID, ActorID: accountID, ActorType: "user",
		TunnelID: created.Lease.ID, OwnerMachineID: "machine_" + suffix, OwnerSessionID: "session_" + suffix, ExpectedGeneration: 999, RequestHash: sha256Bytes("tunnel-stop-replay:" + suffix), IdempotencyKey: "tunnel-stop-replay:" + suffix,
		CorrelationID: "cor_stop_replay_" + suffix, RequestID: "req_stop_replay_" + suffix, SourceMachineID: "machine_" + suffix, Now: now.Add(4 * time.Second),
	})
	if err != nil || !replayed.Replayed {
		t.Fatalf("terminal stop idempotency = %#v, %v", replayed, err)
	}

	// Runtime cleanup can arrive at the deadline before the expiry worker.
	// That ordering must retain expiry as the terminal outcome.
	dueInput := createInput
	dueInput.OperationID, dueInput.LeaseID = "op_stop_due_"+suffix, "prv_stop_due_"+suffix
	dueInput.AuditEventID = "aud_stop_due_create_" + suffix
	dueInput.Endpoint = "https://stop-due-" + suffix + ".tunnel.example.test"
	dueInput.IdempotencyKey = "create-stop-due:" + suffix
	dueInput.RequestHash = sha256Bytes(dueInput.IdempotencyKey)
	dueInput.LeaseDeadline = now.Add(5 * time.Second)
	// A temporary tunnel of a published device takes the device's address, and only the device's machine makes one.
	ofService := dueInput
	ofService.OperationID, ofService.LeaseID, ofService.AuditEventID = "op_service_"+suffix, "prv_service_"+suffix, "aud_service_"+suffix
	ofService.Endpoint, ofService.IdempotencyKey = "https://service-"+suffix+".tunnel.example.test", "create-service:"+suffix
	ofService.RequestHash = sha256Bytes(ofService.IdempotencyKey)
	ofService.AccessMode, ofService.ServiceID, ofService.TargetAddress = "private", "pn_nas_"+suffix, "localhost:8080"
	if _, err := store.CreateTunnelLeaseV1(ctx, ofService); !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("a tunnel of a service that is not there: %v", err)
	}
	if _, err := database.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET seat_state='occupied' WHERE id=$1`, dueInput.OwnerMachineID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.SQL().ExecContext(ctx, `INSERT INTO paperboat.machine_port_names(id,scope,owner_account_id,name,machine_id,created_by,kind,target,address) VALUES($1,'machine',$3,'nas',$2,$3,'host','192.168.31.20','127.100.128.1')`, ofService.ServiceID, ofService.OwnerMachineID, accountID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTunnelLeaseV1(ctx, ofService); err != nil {
		t.Fatal(err)
	}
	var address, service string
	if err := database.SQL().QueryRowContext(ctx, `SELECT origin_address,service_id FROM paperboat.tunnel_routes WHERE tunnel_id=$1`, ofService.LeaseID).Scan(&address, &service); err != nil || address != "192.168.31.20:8080" || service != ofService.ServiceID {
		t.Fatalf("the device's tunnel leads to %s of %s, %v", address, service, err)
	}
	if _, err := database.SQL().ExecContext(ctx, `DELETE FROM paperboat.tunnels WHERE id=$1`, ofService.LeaseID); err != nil {
		t.Fatal(err)
	}
	due, err := store.CreateTunnelLeaseV1(ctx, dueInput)
	if err != nil {
		t.Fatal(err)
	}
	dueStopped, err := store.StopTunnelLeaseV1(ctx, StopTunnelLeaseV1Input{
		OperationID: "op_stop_due_cleanup_" + suffix, AuditEventID: "aud_stop_due_cleanup_" + suffix,
		AccountID: accountID, ActorID: accountID, ActorType: "user", TunnelID: due.Lease.ID,
		OwnerMachineID: due.Lease.OwnerMachineID, OwnerSessionID: due.Lease.OwnerSessionID,
		ExpectedGeneration: 1, RequestHash: sha256Bytes("stop-due:" + suffix), IdempotencyKey: "stop-due:" + suffix,
		CorrelationID: "cor_stop_due_" + suffix, RequestID: "req_stop_due_" + suffix, Now: dueInput.LeaseDeadline,
	})
	if err != nil {
		t.Fatal(err)
	}
	if dueStopped.Lease.TerminalState != "expired" || dueStopped.Lease.Generation != 2 {
		t.Fatalf("cleanup at deadline lost expiry: state=%s generation=%d", dueStopped.Lease.TerminalState, dueStopped.Lease.Generation)
	}

	expireHash := sha256Bytes("tunnel-expire:" + suffix)
	expired, err := store.CreateTunnelLeaseV1(ctx, CreateTunnelLeaseV1Input{
		OperationID: "op_expire_" + suffix, LeaseID: "prv_expire_" + suffix, AuditEventID: "aud_expire_" + suffix,
		AccountID: accountID, ActorID: accountID, ActorType: "user", OwnerMachineID: "machine_expire_" + suffix, OwnerSessionID: "session_expire_" + suffix, OwnerSessionKind: "local_lease",
		TargetScheme: "http", TargetAddress: "localhost:3000", AccessMode: "private", Endpoint: "https://expire-" + suffix + ".tunnel.example.test", LeaseDeadline: now.Add(5 * time.Second), RequestHash: expireHash,
		IdempotencyKey: "tunnel-expire:" + suffix, CorrelationID: "cor_expire_" + suffix, RequestID: "req_expire_" + suffix, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if expired.Lease.OwnerSessionKind != "local_lease" {
		t.Fatal("local lease kind lost in storage")
	}
	ownerHash := sha256Bytes("tunnel-owner:" + suffix)
	ownerLost, err := store.CreateTunnelLeaseV1(ctx, CreateTunnelLeaseV1Input{
		OperationID: "op_owner_" + suffix, LeaseID: "prv_owner_" + suffix, AuditEventID: "aud_owner_" + suffix,
		AccountID: accountID, ActorID: accountID, ActorType: "user", OwnerMachineID: "machine_owner_" + suffix, OwnerSessionID: "session_owner_" + suffix, OwnerSessionKind: "foreground",
		TargetScheme: "http", TargetAddress: "127.0.0.1:4000", AccessMode: "public", Endpoint: "https://owner-" + suffix + ".tunnel.example.test", LeaseDeadline: now.Add(time.Hour), RequestHash: ownerHash,
		IdempotencyKey: "tunnel-owner:" + suffix, CorrelationID: "cor_owner_" + suffix, RequestID: "req_owner_" + suffix, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.SQL().ExecContext(ctx, `UPDATE paperboat.tunnel_leases SET last_renewed_at=$2 WHERE tunnel_id=$1`, ownerLost.Lease.ID, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	// A still-owned lease remains active whatever its tunnel reports.
	for _, state := range []string{"pending", "origin_unreachable", "ready"} {
		live := createInput
		live.OperationID, live.LeaseID, live.AuditEventID = "op_live_"+state+suffix, "prv_live_"+state+suffix, "aud_live_"+state+suffix
		live.Endpoint = "https://live-" + strings.ReplaceAll(state, "_", "-") + suffix + ".tunnel.example.test"
		live.IdempotencyKey, live.RequestHash = "live-"+state+suffix, sha256Bytes("live-"+state+suffix)
		createdLive, err := store.CreateTunnelLeaseV1(ctx, live)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.SQL().ExecContext(ctx, `UPDATE paperboat.tunnels SET summary_code=$2 WHERE id=$1`, createdLive.Lease.ID, state); err != nil {
			t.Fatal(err)
		}
	}
	reconciled, err := store.ReconcileTunnelLeasesV1(ctx, ReconcileTunnelLeasesV1Input{
		ActorID: accountID, ActorType: "system", CorrelationID: "cor_reconcile_" + suffix, RequestID: "req_reconcile_" + suffix,
		Now: now.Add(10 * time.Second), OwnerGrace: 30 * time.Second, Limit: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Reconciliation is global; other integration fixtures may also be due.
	// Keep exact assertions for every lease owned by this test's account.
	owned := func(rows []TunnelLeaseRecord) []TunnelLeaseRecord {
		var result []TunnelLeaseRecord
		for _, row := range rows {
			if row.AccountID == accountID {
				result = append(result, row)
			}
		}
		return result
	}
	reconciled.Expired, reconciled.OwnerLost = owned(reconciled.Expired), owned(reconciled.OwnerLost)
	if len(reconciled.Expired) != 1 || reconciled.Expired[0].ID != expired.Lease.ID || len(reconciled.OwnerLost) != 1 || reconciled.OwnerLost[0].ID != ownerLost.Lease.ID {
		t.Fatalf("reconciliation did not return exact fixture leases: expired=%d owner_lost=%d", len(reconciled.Expired), len(reconciled.OwnerLost))
	}
	if reconciled.Expired[0].Generation != 2 || reconciled.OwnerLost[0].Generation != 2 {
		t.Fatalf("reconciliation did not advance generation: expired=%d owner_lost=%d", reconciled.Expired[0].Generation, reconciled.OwnerLost[0].Generation)
	}
	listed := func(state string) []dbsqlc.Tunnel {
		t.Helper()
		page, err := database.Queries().ListTunnelPageV1(ctx, dbsqlc.ListTunnelPageV1Params{AccountID: accountID, State: state, Lifetime: "temporary", RowLimit: 100})
		if err != nil {
			t.Fatal(err)
		}
		rows, err := database.Queries().ListTunnelsByIDV1(ctx, page.Ids)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	active := listed("active")
	if len(active) != 3 {
		t.Fatalf("active inventory count=%d want 3 live leases", len(active))
	}
	for _, lease := range active {
		if lease.DeletedAt.Valid {
			t.Fatal("active inventory contains terminal lease")
		}
	}
	if history := listed("owner_disconnected"); len(history) != 1 || history[0].ID != ownerLost.Lease.ID || !history[0].DeletedAt.Valid {
		t.Fatalf("owner-disconnected history = %+v", history)
	}
	if _, err := store.RenewTunnelLeaseV1(ctx, RenewTunnelLeaseV1Input{
		AccountID: accountID, ActorID: accountID, TunnelID: ownerLost.Lease.ID, OwnerMachineID: ownerLost.Lease.OwnerMachineID, OwnerSessionID: ownerLost.Lease.OwnerSessionID,
		LeaseDeadline: now.Add(2 * time.Hour), Now: now.Add(11 * time.Second),
	}); !errors.Is(err, ErrTunnelLeaseTerminal) {
		t.Fatalf("owner-lost renewal: %v", err)
	}
	for _, tc := range []struct {
		tunnel, event, want string
	}{
		{created.Lease.ID, "tunnel.stopped", strings.TrimPrefix(createInput.Endpoint, "https://")},
		{expired.Lease.ID, "tunnel.expired", "expire-" + suffix + ".tunnel.example.test"},
		{ownerLost.Lease.ID, "tunnel.owner_lost", "owner-" + suffix + ".tunnel.example.test"},
	} {
		var got string
		if err := database.SQL().QueryRowContext(ctx, `SELECT coalesce(metadata->>'hostname','') FROM paperboat.audit_events WHERE resource_id=$1 AND event_type=$2`, tc.tunnel, tc.event).Scan(&got); err != nil {
			t.Fatalf("%s %s: %v", tc.tunnel, tc.event, err)
		}
		if got != tc.want {
			t.Fatalf("%s %s hostname = %q, want %q", tc.tunnel, tc.event, got, tc.want)
		}
	}

}

func sha256Bytes(value string) []byte {
	hash := sha256.Sum256([]byte(value))
	return hash[:]
}

func TestSharedLeaseMachineAuthorityOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL DSN required")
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
	defer database.Close()
	if err = db.Migrate(context.Background(), database); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	owner, member, team, machine := "sp_owner_"+suffix, "sp_member_"+suffix, "sp_team_"+suffix, "sp_machine_"+suffix
	for _, account := range []string{owner, member} {
		if _, err = tx.Exec(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@invalid.test','active')`, account); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner); err != nil {
		t.Fatal(err)
	}
	// Shared tunnel authority requires an active paid team as well as an exact grant.
	if _, err = tx.Exec(ctx, `INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour')`, "shared-tunnel-billing-"+suffix, team); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true),($1,$3,1,'member',true)`, team, owner, member); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,online,configured_capabilities) VALUES($1,$2,$1,'linux','amd64','/workspace','online',true,ARRAY['tunnel_host']::text[])`, machine, owner); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, team, machine, owner); err != nil {
		t.Fatal(err)
	}
	// The member's tunnel_manage rule in the team policy (stored rows only; this test
	// checks the authority query inside one rolled-back transaction).
	if _, err = tx.Exec(ctx, `WITH p AS (INSERT INTO paperboat.workspace_policies(team_id,version,source,digest) VALUES($1,1,'{}','test') RETURNING id)
INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports) SELECT id,0,false,'account',$3,'machine',$2,'tunnel_manage',int4range(1,65536) FROM p`, team, machine, member); err != nil {
		t.Fatal(err)
	}
	check := func(actor, mode string, wantShared bool, wantErr error) {
		t.Helper()
		shared, e := verifyLeaseMachineAuthority(tx.QueryRow(ctx, leaseMachineAuthoritySQL, actor, machine, true), mode)
		if shared != wantShared || !errors.Is(e, wantErr) {
			t.Fatalf("%s %s shared=%v err=%v", actor, mode, shared, e)
		}
	}
	check(owner, "public", false, nil)
	check(member, "private", true, nil)
	check(member, "team", true, nil)
	check(member, "public", false, ErrLeasePublicationDenied)
	// Not online: whoever may open tunnels there hears that, a stranger does not.
	if _, err = tx.Exec(ctx, `UPDATE paperboat.user_machines SET state='offline',online=false WHERE id=$1`, machine); err != nil {
		t.Fatal(err)
	}
	for actor, offline := range map[string]bool{owner: true, member: true, "stranger-" + suffix: false} {
		_, e := orOffline(func(online bool) (bool, error) {
			return verifyLeaseMachineAuthority(tx.QueryRow(ctx, leaseMachineAuthoritySQL, actor, machine, online), "private")
		})
		if !errors.Is(e, ErrOwnerNotFound) || errors.Is(e, ErrOwnerOffline) != offline {
			t.Fatalf("%s on an offline machine: %v, offline %v", actor, e, offline)
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE paperboat.user_machines SET state='online',online=true WHERE id=$1`, machine); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `UPDATE paperboat.user_machines SET owner_team_id=$1 WHERE id=$2`, team, machine); err != nil {
		t.Fatal(err)
	}
	check(owner, "private", false, ErrOwnerNotFound)
	check(member, "private", true, nil)
	if _, err = tx.Exec(ctx, `UPDATE paperboat.user_machines SET configured_capabilities='{}' WHERE id=$1`, machine); err != nil {
		t.Fatal(err)
	}
	check(member, "private", false, ErrOwnerNotFound)
	if _, err = tx.Exec(ctx, `UPDATE paperboat.user_machines SET configured_capabilities=ARRAY['tunnel_host']::text[] WHERE id=$1`, machine); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, team, member); err != nil {
		t.Fatal(err)
	}
	check(member, "private", false, ErrOwnerNotFound)
}
