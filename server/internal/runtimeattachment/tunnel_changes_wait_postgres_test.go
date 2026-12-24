package runtimeattachment

import (
	"context"
	"strings"
	"testing"
	"time"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/server/internal/carrierauth"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

type tunnelChangesResult struct {
	answer  runtimewire.TunnelChanges
	err     error
	elapsed time.Duration
}

// A tunnel change request with a wait and nothing to report is held, and a write to an assignment of that edge answers
// it at once with the route, so every edge learns of a new temporary tunnel together. A request without a wait answers at
// once, and a write for another edge does not wake it.
func TestTunnelChangesHeldUntilAnAssignmentIsWrittenOnPostgres(t *testing.T) {
	f := newAgentFixture(t, "epwait")
	ctx := f.ctx
	hub := machineevents.NewHub(f.database.Pool(), f.database.Direct())
	f.service.Events = hub
	listening, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		for listening.Err() == nil {
			_ = hub.ListenFor(listening, time.Minute)
		}
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) { // LISTEN is attached; its start wakes every waiter once
		var listeners int
		if err := f.database.SQL().QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND query='LISTEN machine_events'`).Scan(&listeners); err == nil && listeners > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the LISTEN session never attached")
		}
	}
	watching := func(nodes ...string) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
			held := true
			for _, node := range nodes {
				held = held && hub.Watching(EdgeEventKey(node))
			}
			if held {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the held pulls of %v never subscribed", nodes)
			}
		}
	}
	register := func(lease string) {
		t.Helper()
		host := strings.ReplaceAll(lease, "_", "-") + ".tunnel.example.test"
		f.lease(t, testutil.LeasedTunnel{ID: lease, Host: host})
	}
	register(f.prefix + "_first")
	capable := []string{runtimewire.CapabilityEndpoints, runtimewire.CapabilityTunnelEndpoints}
	for _, edge := range []carrierauth.LeaseEdgeIdentity{f.edge, f.backupEdge} {
		if _, err := pull(f.service, ctx, edge, capable); err != nil {
			t.Fatal(err)
		}
	}
	request := f.request
	request.Capabilities = capable
	if _, err := f.service.Attach(ctx, f.proof, request); err != nil {
		t.Fatal(err)
	}
	full, err := f.service.TunnelChanges(ctx, f.edge, capable, "", 0)
	if err != nil || !full.Everything {
		t.Fatalf("first answer = %+v, %v", full, err)
	}
	backupFull, err := f.service.TunnelChanges(ctx, f.backupEdge, capable, "", 0)
	if err != nil || !backupFull.Everything {
		t.Fatalf("backup first answer = %+v, %v", backupFull, err)
	}
	// Older than the overlap: nothing is left to report.
	f.exec(t, `UPDATE endpoint_edge_assignments SET changed_at=now()-interval '1 minute'`)
	held2 := func(edge carrierauth.LeaseEdgeIdentity, since string, wait time.Duration) <-chan tunnelChangesResult {
		out := make(chan tunnelChangesResult, 1)
		go func() {
			started := time.Now()
			answer, err := f.service.TunnelChanges(ctx, edge, capable, since, wait)
			out <- tunnelChangesResult{answer, err, time.Since(started)}
		}()
		return out
	}

	// Without wait_ms the pull answers at once, as before.
	if r := <-held2(f.edge, full.Cursor, 0); r.err != nil || len(r.answer.RouteIDs) != 0 || r.elapsed > time.Second {
		t.Fatalf("request without a wait = %d routes, %v after %v", len(r.answer.RouteIDs), r.err, r.elapsed)
	}
	// A write for the other edge does not wake a held pull.
	held := held2(f.backupEdge, backupFull.Cursor, 800*time.Millisecond)
	other := held2(f.edge, full.Cursor, 800*time.Millisecond)
	watching(f.edge.NodeID, f.backupEdge.NodeID)
	f.exec(t, `UPDATE endpoint_edge_assignments SET changed_at=clock_timestamp() WHERE edge_node_id=$1`, f.node)
	if r := <-held; r.err != nil || r.elapsed < 700*time.Millisecond || len(r.answer.RouteIDs) != 0 {
		t.Fatalf("backup pull = %d routes after %v, %v; want it held for its whole wait", len(r.answer.RouteIDs), r.elapsed, r.err)
	}
	<-other
	f.exec(t, `UPDATE endpoint_edge_assignments SET changed_at=now()-interval '1 minute'`)

	// A new temporary tunnel answers the held pull of each edge with the route, by notification: a pull that ran out its
	// 5 s hold would answer with nothing.
	heldFirst := held2(f.edge, full.Cursor, 5*time.Second)
	heldBackup := held2(f.backupEdge, backupFull.Cursor, 5*time.Second)
	watching(f.edge.NodeID, f.backupEdge.NodeID)
	second := f.prefix + "_second"
	written := time.Now()
	register(second)
	for name, ch := range map[string]<-chan tunnelChangesResult{"first edge": heldFirst, "second edge": heldBackup} {
		r := <-ch
		got := r.answer.RouteIDs
		if r.err != nil || len(got) != 1 || got[0] != (testutil.LeasedTunnel{ID: second}).Route() || time.Since(written) >= 5*time.Second {
			t.Fatalf("%s: held pull = %d routes, %v, answered %v after the write", name, len(got), r.err, time.Since(written))
		}
	}
}
