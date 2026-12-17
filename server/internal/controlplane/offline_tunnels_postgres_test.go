package controlplane

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// G-17 (golden 2026-12-17): the machine of a served tunnel stopped; its carrier ended at once (closed_by_peer) but the
// machine is swept offline only 90 s later, so the edges answered 503 tunnel_starting or 404 for minutes. The offline
// list names the tunnel as soon as every carrier of its machine ended after being ready, while the machine is still
// marked online; a tunnel whose machine has a ready carrier, or whose new carrier was never ready yet (starting), is
// not listed; a machine swept offline is.
func TestOfflineTunnelsListAStoppedMachinesTunnelAtOnce(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	f := newTunnelEdgeAcceptanceFixture(fmt.Sprintf("off%d", time.Now().UnixNano()), time.Now().UTC().Truncate(time.Microsecond))
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=$1`, f.accountID)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, f.nodeID)
	})
	f.insertBase(t, store)
	f.insertEngine(t, store)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE paperboat.control_tunnel_nodes SET public_ingress_verified_at=now() WHERE id=$1`, f.nodeID)
	exec(`UPDATE paperboat.user_machines SET online=true WHERE id=$1`, f.hostOne)
	var eligible bool
	if err := store.SQL().QueryRowContext(ctx, `SELECT paperboat.node_workspace_edge_eligible($1,$2,NULL)`, f.nodeID, f.accountID).Scan(&eligible); err != nil || !eligible {
		t.Fatalf("fixture edge not eligible for the account (%v): the test would pass vacuously", err)
	}
	var endpoint string
	if err := store.SQL().QueryRowContext(ctx, `SELECT substring(stable_endpoint from 9) FROM paperboat.tunnels WHERE id=$1`, f.tunnelID).Scan(&endpoint); err != nil {
		t.Fatal(err)
	}
	listed := func() bool {
		t.Helper()
		got, err := offlineTunnels(ctx, store, f.nodeID)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range got {
			if o.Hostname == endpoint {
				if !o.Tunnel {
					t.Fatalf("%s listed without Tunnel: the edge would answer the preview page", endpoint)
				}
				return true
			}
		}
		return false
	}
	carrier := `UPDATE paperboat.runtime_carrier_attachments SET ready=$2,ever_ready=$3 WHERE machine_id=$1`
	exec(carrier, f.hostOne, true, true)
	if listed() {
		t.Fatal("a tunnel served by a ready carrier is listed offline")
	}
	exec(carrier, f.hostOne, false, true) // the daemon stopped: its carrier ended (Service.Observe ready=false)
	stopped := time.Now()
	if !listed() {
		t.Fatal("a tunnel whose machine's every carrier ended after being ready is not listed while the machine is still online")
	}
	t.Logf("listed %s after the carrier ended, with the machine still marked online (the offline sweep takes 90 s)", time.Since(stopped))
	exec(carrier, f.hostOne, false, false) // a new admission (the daemon came back) not ready yet: starting, not stopped
	if listed() {
		t.Fatal("a tunnel whose new carrier is not ready yet is listed offline instead of starting")
	}
	exec(`UPDATE paperboat.user_machines SET state='offline',online=false WHERE id=$1`, f.hostOne)
	if !listed() {
		t.Fatal("a tunnel whose machine was swept offline is not listed")
	}
}
