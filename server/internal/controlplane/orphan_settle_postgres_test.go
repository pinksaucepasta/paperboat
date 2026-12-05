// TestOrphanOperationsSettledBySweepsOnPostgres proves the orphan-operation
// sweeps: a preview.create whose lease went terminal is failed by the
// reconcile (preview_lease_expired), a preview.create whose lease row is gone
// is failed by the same reconcile's bounded sweep (preview_lease_gone), and
// route/tunnel operations whose resource rows are gone are failed by
// RefreshPendingStateOperations (route_gone/tunnel_gone) — while operations
// on live resources stay running for their readiness/drain projections.
// Requires isolated PostgreSQL: PAPERBOAT_TEST_DATABASE_DSN.
package controlplane

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
)

func TestOrphanOperationsSettledBySweepsOnPostgres(t *testing.T) {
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
	t.Cleanup(func() { database.Close() })
	if err := db.Migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	suffix := fmt.Sprintf("orph%s", time.Now().UTC().Format("150405000000000"))
	account, machine := "u_"+suffix, "m_"+suffix
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := database.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$2,$3,'active')`, account, "w_"+suffix, suffix+"@example.test")
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,alias,state,online,configured_capabilities,updated_at) VALUES($1,$2,$1,'linux','amd64','/workspace',$1,'online',true,ARRAY['preview_launch']::text[],now()-interval '1 hour')`, machine, account)
	t.Cleanup(func() {
		database.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=$1`, account)
	})
	now := time.Now().UTC().Truncate(time.Microsecond)
	op := func(id, kind, resource, typ, state, phase string, progress int) {
		t.Helper()
		exec(`INSERT INTO paperboat.operations(id,account_id,idempotency_key,request_hash,operation_type,resource_kind,resource_id,phase,state,progress,retrying,outcome,correlation_id,created_at,updated_at) VALUES($1,$2,$1,decode(repeat('ab',32),'hex'),$3,$4,$5,$6,$7,$8,false,'changed',$1,$9,$9)`,
			id, account, typ, kind, resource, phase, state, progress, now.Add(-time.Hour))
	}
	stateOf := func(id string) (state, phase string, progress int, code *string, completed bool) {
		t.Helper()
		var c *string
		var done *time.Time
		if err := database.SQL().QueryRowContext(ctx, `SELECT state,phase,progress,error_code,completed_at FROM paperboat.operations WHERE id=$1`, id).Scan(&state, &phase, &progress, &c, &done); err != nil {
			t.Fatal(err)
		}
		return state, phase, progress, c, done != nil
	}
	mustFailed := func(id, wantCode string) {
		t.Helper()
		state, phase, progress, code, done := stateOf(id)
		if state != "failed" || phase != "failed" || progress != 100 || code == nil || *code != wantCode || !done {
			t.Fatalf("%s = state %s phase %s progress %d code %v done %v, want failed/failed/100/%s/done", id, state, phase, progress, code, done, wantCode)
		}
	}
	mustRunning := func(id string) {
		t.Helper()
		state, _, _, _, _ := stateOf(id)
		if state != "running" {
			t.Fatalf("%s = %s, want running", id, state)
		}
	}

	// 1. preview.create open while its lease expires: the reconcile fails it.
	exec(`INSERT INTO paperboat.preview_leases(id,endpoint,account_id,actor_id,owner_machine_id,owner_session_id,owner_session_kind,target_scheme,target_address,access_mode,lease_deadline,user_deadline,terminal_state,created_at) VALUES('pl_exp_`+suffix+`','https://exp-`+suffix+`.example.test',$1,$1,$2,'s1','local_lease','http','127.0.0.1:3000','private',now()+interval '1 hour',now()-interval '1 minute','active',now()-interval '1 day')`, account, machine)
	op("op_exp_"+suffix, "preview_lease", "pl_exp_"+suffix, "preview.create", "running", "connecting", 60)
	// 2. preview.create on a lease whose row is already gone (retention /
	// machine cascade took it): the reconcile's bounded sweep fails it.
	op("op_gone_"+suffix, "preview_lease", "pl_gone_"+suffix, "preview.create", "running", "connecting", 60)
	// 3. preview.create on a live lease: stays running for the readiness path.
	exec(`INSERT INTO paperboat.preview_leases(id,endpoint,account_id,actor_id,owner_machine_id,owner_session_id,owner_session_kind,target_scheme,target_address,access_mode,lease_deadline,terminal_state,created_at) VALUES('pl_live_`+suffix+`','https://live-`+suffix+`.example.test',$1,$1,$2,'s1','local_lease','http','127.0.0.1:3001','private',now()+interval '1 hour','active',now()-interval '1 day')`, account, machine)
	op("op_live_"+suffix, "preview_lease", "pl_live_"+suffix, "preview.create", "running", "connecting", 60)

	store, err := previewtunnelstore.New(database)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReconcilePreviewLeasesV1(ctx, previewtunnelstore.ReconcilePreviewLeasesV1Input{
		ActorID: "test", ActorType: "system", CorrelationID: "cor_" + suffix, RequestID: "req_" + suffix,
		OwnerGrace: time.Minute, BackgroundOwnerGrace: time.Minute, Limit: 100, Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	mustFailed("op_exp_"+suffix, "preview_lease_expired")
	mustFailed("op_gone_"+suffix, "preview_lease_gone")
	mustRunning("op_live_" + suffix)

	// 4. route/tunnel orphans: failed by the pending-state sweep.
	exec(`INSERT INTO paperboat.tunnels(id,account_id,name,desired_state,access_mode,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,summary_code,created_at) VALUES('tun_`+suffix+`',$1,'t1','active','private','endpoint_11111111-1111-4111-8111-111111111111','https://t-`+suffix+`.example.test',$2,$1,'pending',now()-interval '1 day')`, account, machine)
	exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,origin_scheme,origin_address,desired_state,created_by_actor_id,updated_by_actor_id,deleted_at) VALUES('rte_del_`+suffix+`','tun_`+suffix+`','old','http','catch_all','http','127.0.0.1:1','deleted',$1,$1,now()-interval '1 hour')`, account)
	op("op_rtgone_"+suffix, "route", "rte_gone_"+suffix, "route.create", "running", "connecting", 60)
	op("op_rtdel_"+suffix, "route", "rte_del_"+suffix, "route.create", "running", "connecting", 60)
	op("op_tgone_"+suffix, "tunnel", "tun_gone_"+suffix, "tunnel.create", "running", "connecting", 40)
	if err := tunnelv1.RefreshPendingStateOperations(ctx, database.Pool(), now); err != nil {
		t.Fatal(err)
	}
	mustFailed("op_rtgone_"+suffix, "route_gone")
	mustFailed("op_rtdel_"+suffix, "route_gone")
	mustFailed("op_tgone_"+suffix, "tunnel_gone")
	mustRunning("op_live_" + suffix)
}
