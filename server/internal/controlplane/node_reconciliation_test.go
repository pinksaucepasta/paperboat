package controlplane

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"
)

func TestControlTunnelNodeStaleAfterAllowsNormalHeartbeatCadence(t *testing.T) {
	if got := ControlTunnelNodeStaleAfter(); got != 2*time.Minute {
		t.Fatalf("stale window = %s, want 2m", got)
	}
	if 5*time.Second >= ControlTunnelNodeStaleAfter() {
		t.Fatal("normal five-second heartbeat cadence would be fenced")
	}
}

func TestReconcileStaleNodesFencesConnectorAndAdvancesRoute(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.control_tunnel_nodes SET state='offline',ready=false WHERE state IN ('registered','ready')`); err != nil {
		t.Fatal(err)
	}
	suffix := time.Now().Format("150405.000000000")
	seedUsageScope(t, store, suffix)
	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	environmentID, nodeID, routeID, helperID := "env_"+suffix, "node_"+suffix, "route_"+suffix, "hlp_"+suffix
	machineID := seedConnectorTestMachine(t, store, environmentID)
	if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.control_tunnel_nodes SET state='ready',ready=true,last_heartbeat_at=$2 WHERE id=$1`, nodeID, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_helpers (id,environment_id,key_thumbprint,public_key,state) VALUES ($1,$2,'sha256:test',$3,'active')`, helperID, environmentID, make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_connector_generations (environment_id,machine_id,generation,edge_pool,edge_node_id,state,admission_jti_hash,expires_at) VALUES ($1,$2,1,'default',$3,'admitted',$4,$5)`, environmentID, machineID, nodeID, []byte("admission-hash"), now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.control_routes SET applied_revision=1,applied_node_id=$2,applied_generation=1 WHERE id=$1`, routeID, nodeID); err != nil {
		t.Fatal(err)
	}
	service := NewEdgeService(store, "test")
	service.SetClock(func() time.Time { return now })
	count, err := service.ReconcileStaleNodes(ctx, now.Add(-30*time.Second), 10)
	if err != nil || count != 1 {
		t.Fatalf("reconcile count=%d err=%v", count, err)
	}
	var nodeState, connectorState string
	var ready bool
	var generation, desiredRevision, appliedRevision int64
	var assigned bool
	if err := store.SQL().QueryRowContext(ctx, `SELECT state,ready FROM paperboat.control_tunnel_nodes WHERE id=$1`, nodeID).Scan(&nodeState, &ready); err != nil {
		t.Fatal(err)
	}
	if err := store.SQL().QueryRowContext(ctx, `SELECT state,generation,edge_node_id IS NOT NULL FROM paperboat.control_connector_generations WHERE environment_id=$1`, environmentID).Scan(&connectorState, &generation, &assigned); err != nil {
		t.Fatal(err)
	}
	if err := store.SQL().QueryRowContext(ctx, `SELECT desired_revision,applied_revision FROM paperboat.control_routes WHERE id=$1`, routeID).Scan(&desiredRevision, &appliedRevision); err != nil {
		t.Fatal(err)
	}
	if nodeState != "offline" || ready || connectorState != "pending" || generation != 2 || assigned || desiredRevision != 2 || appliedRevision != 0 {
		t.Fatalf("node=%s/%v connector=%s gen=%d assigned=%v route=%d/%d", nodeState, ready, connectorState, generation, assigned, desiredRevision, appliedRevision)
	}
	count, err = service.ReconcileStaleNodes(ctx, now.Add(-30*time.Second), 10)
	if err != nil || count != 0 {
		t.Fatalf("repeat reconcile count=%d err=%v", count, err)
	}
}

func TestObserveRoutesDetachesARevokedRoute(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	suffix := "observe_" + time.Now().Format("150405.000000000")
	seedUsageScope(t, store, suffix)
	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	nodeID, routeID := "node_"+suffix, "route_"+suffix
	if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.control_tunnel_nodes SET state='ready',ready=true,last_heartbeat_at=$2 WHERE id=$1`, nodeID, now); err != nil {
		t.Fatal(err)
	}
	service := NewEdgeService(store, "test")
	service.SetClock(func() time.Time { return now })
	if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.control_routes SET applied_revision=1,applied_node_id=$2,applied_generation=4,desired_state='detaching',desired_revision=2 WHERE id=$1`, routeID, nodeID); err != nil {
		t.Fatal(err)
	}
	if err := service.ObserveRoutes(ctx, nodeID, nil); err != nil {
		t.Fatal(err)
	}
	var state string
	var appliedRevision int64
	var stillAssigned bool
	if err := store.SQL().QueryRowContext(ctx, `SELECT desired_state,applied_revision,applied_node_id IS NOT NULL FROM paperboat.control_routes WHERE id=$1`, routeID).Scan(&state, &appliedRevision, &stillAssigned); err != nil {
		t.Fatal(err)
	}
	if state != "detached" || appliedRevision != 2 || stillAssigned {
		t.Fatalf("detached route = %s/%d assigned=%v", state, appliedRevision, stillAssigned)
	}
}

func seedConnectorTestMachine(t *testing.T, store interface{ SQL() *sql.DB }, environmentID string) string {
	t.Helper()
	userID, machineID := "user_"+environmentID, "machine_"+environmentID
	ctx := context.Background()
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$2,$3,'active')`, userID, "workos_"+userID, userID+"@example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.control_environments SET owner_user_id=$2 WHERE id=$1`, environmentID, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machines (id,user_id,environment_id,platform,architecture,workspace_root) VALUES ($1,$2,$3,'linux','unknown','/workspace')`, machineID, userID, environmentID); err != nil {
		t.Fatal(err)
	}
	return machineID
}

func TestReconcileExpiredDrainsFinalizesOnlyExpiredWithinBatch(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.control_tunnel_nodes SET state='offline',ready=false WHERE state='draining'`); err != nil {
		t.Fatal(err)
	}
	suffix := "drain_" + time.Now().Format("150405.000000000")
	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	ids := []string{"a_" + suffix, "b_" + suffix, "c_" + suffix, "future_" + suffix}
	for i, id := range ids {
		deadline := now.Add(-time.Minute)
		if id == ids[3] {
			deadline = now.Add(10 * time.Minute)
		}
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_tunnel_nodes (id,edge_pool,protocol_version,process_epoch,state,ready,drain_deadline) VALUES ($1,'default','1.0',$2,'draining',false,$3)`, id, fmt.Sprint("epoch_", suffix, i), deadline); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, id)
		})
	}
	service := NewEdgeService(store, "test")
	service.SetClock(func() time.Time { return now })
	state := func(id string) string {
		var s string
		if err := store.SQL().QueryRowContext(ctx, `SELECT state FROM paperboat.control_tunnel_nodes WHERE id=$1`, id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if count, err := service.ReconcileExpiredDrains(ctx, now, 2); err != nil || count != 2 {
		t.Fatalf("first batch count=%d err=%v, want 2", count, err)
	}
	if count, err := service.ReconcileExpiredDrains(ctx, now, 2); err != nil || count != 1 {
		t.Fatalf("second batch count=%d err=%v, want 1", count, err)
	}
	for _, id := range ids[:3] {
		if got := state(id); got != "offline" {
			t.Errorf("expired drain %s state = %s, want offline", id, got)
		}
	}
	if got := state(ids[3]); got != "draining" {
		t.Errorf("unexpired drain state = %s, want draining", got)
	}
	if count, err := service.ReconcileExpiredDrains(ctx, now, 2); err != nil || count != 0 {
		t.Fatalf("repeat count=%d err=%v, want 0", count, err)
	}
}

// An edge that stops reports draining without a deadline; when it never comes back its region must not stay draining.
func TestReconcileStaleNodesTakesASilentStoppedEdgeOffline(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	suffix := time.Now().Format("150405.000000000")
	now := time.Date(2001, 1, 1, 12, 0, 0, 0, time.UTC) // older than every other test's heartbeat
	nodes := []struct {
		id        string
		heartbeat time.Time
		deadline  any
		want      string
	}{
		{"stopped_" + suffix, now.Add(-time.Hour), nil, "offline"},
		{"stopping_" + suffix, now.Add(-5 * time.Minute), nil, "draining"},
		{"drained_" + suffix, now.Add(-time.Hour), now.Add(time.Hour), "draining"},
	}
	for _, n := range nodes {
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_tunnel_nodes (id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,drain_deadline) VALUES ($1,'default','1.0',$2,'draining',false,$3,$4)`, n.id, "epoch_"+n.id, n.heartbeat, n.deadline); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, n.id)
		})
	}
	service := NewEdgeService(store, "test")
	service.SetClock(func() time.Time { return now })
	if _, err := service.ReconcileStaleNodes(ctx, now.Add(-time.Minute), 100); err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		var got string
		if err := store.SQL().QueryRowContext(ctx, `SELECT state FROM paperboat.control_tunnel_nodes WHERE id=$1`, n.id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != n.want {
			t.Errorf("%s state = %s, want %s", n.id, got, n.want)
		}
	}
}
