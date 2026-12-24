package runtimeattachment

import (
	"encoding/hex"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/ingressprojection"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

// Edge phases of a worker handover: the route is on the old carrier only; on both (from the new worker's
// attach the edge may hold the route on the new carrier before it reports anything, and prefers it; the old
// one is the fallback), so both must be authorized; on the new carrier only.
const (
	handoverOld int32 = iota
	handoverBoth
	handoverNew
)

// checkWorkerHandover runs pb update's worker handover for a public tunnel and an engine tunnel while
// the edge sends each a request every 50 ms on the carrier it holds the route on. Every request needs
// an ingress decision for that carrier (Linux test VM prefix1, 2026-11-05: the next worker's attachment
// withdrew the old carrier's decisions before the new carrier served the routes, and 20 tunnel and 16
// tunnel requests failed for 4.6 s). After the run f.request is the new worker's.
func checkWorkerHandover(t *testing.T, f *agentFixture, control *controlplane.EdgeService, tunnelRoute string) {
	t.Helper()
	both := []string{runtimewire.CapabilityEndpoints, runtimewire.CapabilityTunnelEndpoints}
	f.request.Capabilities = both
	lease := f.prefix + "_handover"
	host := "handover-" + strings.ReplaceAll(f.prefix, "_", "-") + ".tunnel.example.test"
	// Its summary stays pending: the decision must not wait for the machine's readiness (see "before readiness" below).
	temporary := testutil.LeasedTunnel{ID: lease, Host: host}
	f.lease(t, temporary)
	leasedRoute := temporary.Route()
	carrierOn := func(a runtimewire.HostAdmission) runtimewire.Admission {
		t.Helper()
		if a.Backup != nil && a.Backup.Binding.EdgeNodeID == f.node {
			return *a.Backup
		}
		if a.Admission.Binding.EdgeNodeID != f.node {
			t.Fatalf("no carrier to %s in %+v", f.node, a)
		}
		return a.Admission
	}
	// The edge holds the carrier up and the tunnel routes on it ready.
	serve := func(carrier runtimewire.Admission, routes bool) {
		t.Helper()
		observations := []runtimewire.Observation{{RouteID: f.route, SessionID: carrier.Binding.SessionID, AttachmentGeneration: carrier.AttachmentGeneration, Ready: true}}
		if err := f.service.Observe(f.ctx, f.edge, observations); err != nil {
			t.Fatal(err)
		}
		if !routes {
			return
		}
		rows, err := control.ListTunnelEdgeRouteAssignmentsForNodeV1(f.ctx, f.node, f.edge.ProcessEpoch)
		if err != nil || len(rows) != 2 {
			t.Fatalf("tunnel route snapshot = %d rows, %v", len(rows), err)
		}
		reports := []controlplane.RouteObservation{}
		for _, row := range rows {
			reports = append(reports, controlplane.RouteObservation{
				RouteID: row.RouteID, AssignmentID: row.AssignmentID, AssignmentGeneration: row.AssignmentGeneration, RouteRevision: row.RouteRevision,
				EdgeNodeID: f.node, EdgeProcessEpoch: f.edge.ProcessEpoch, ConnectorID: row.ConnectorID, HostID: row.HostID,
				ConnectorGeneration: 1, ConnectorSessionID: row.ConnectorSessionID, ConnectorProcessGeneration: row.ConnectorProcessGeneration,
				ConfigGeneration: row.ConfigGeneration, ConfigContentHash: "sha256:" + hex.EncodeToString(row.ConfigContentHash),
				AccessMode: row.AccessMode, ViewerPolicyGeneration: row.ViewerPolicyGeneration, ObservedState: "ready",
			})
		}
		if err := control.ObserveRoutes(f.ctx, f.node, reports); err != nil {
			t.Fatal(err)
		}
	}
	attach := func(request runtimewire.Request) runtimewire.Admission {
		t.Helper()
		a, err := f.service.Attach(f.ctx, f.proof, request)
		if err != nil {
			t.Fatal(err)
		}
		return carrierOn(a)
	}
	// authorized reports, per route, the carrier sessions the edge's ingress authority admits now.
	authorized := func() (map[string]map[string]bool, error) {
		decisions, err := ingressprojection.SQLIngressSource{DB: f.database, Quota: openQuota{}}.Edge(f.ctx, f.node, f.edge.ProcessEpoch)
		out := map[string]map[string]bool{leasedRoute: {}, tunnelRoute: {}}
		for _, d := range decisions {
			if sessions, ok := out[d.Binding.RouteID]; ok {
				sessions[d.SessionID] = true
			}
		}
		return out, err
	}

	old := attach(f.request)
	if got, err := authorized(); err != nil || len(got[leasedRoute]) != 0 {
		t.Fatalf("a tunnel route this edge has not reported serving is authorized: %v, %v", got, err)
	}
	// Before readiness: the edge serves the route on the carrier, so it gets the decision at once, without waiting for
	// the host's readiness report (every holder serving, then the host's retry): india/anvit 2026-12-17 02:40Z served
	// smooth-orange-station-4603 ~6 s after us-west-1 and refused visitors meanwhile.
	serve(old, true)
	if got, err := authorized(); err != nil || !got[leasedRoute][old.Binding.SessionID] || !got[tunnelRoute][old.Binding.SessionID] {
		t.Fatalf("before readiness, the carrier of the edge serving the temporary tunnel is not authorized: %v, %v", got, err)
	}
	other, err := ingressprojection.SQLIngressSource{DB: f.database, Quota: openQuota{}}.Edge(f.ctx, f.backupNode, f.backupEdge.ProcessEpoch)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range other {
		if d.Binding.RouteID == leasedRoute {
			t.Fatalf("an edge that has not reported serving the temporary tunnel got its decision: %+v", d)
		}
	}
	f.exec(t, `UPDATE tunnels SET summary_code='ready' WHERE id=$1`, lease)

	var phase, samples atomic.Int32
	var next atomic.Value
	next.Store("")
	var mu sync.Mutex
	// A sample and the private-access check below never overlap: a private temporary tunnel has no public decision.
	var privateWindow sync.RWMutex
	var failures []string
	var slowest time.Duration
	stop := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
			privateWindow.RLock()
			at, p, fresh := time.Now(), phase.Load(), next.Load().(string)
			got, err := authorized()
			took := time.Since(at)
			privateWindow.RUnlock()
			mu.Lock()
			slowest = max(slowest, took)
			for _, route := range []string{leasedRoute, tunnelRoute} {
				onOld, onNew := got[route][old.Binding.SessionID], fresh != "" && got[route][fresh]
				if err != nil || (p == handoverOld && !onOld) || (p == handoverBoth && (!onOld || !onNew)) || (p == handoverNew && !onNew) {
					failures = append(failures, route+" in phase "+string('0'+rune(p))+": "+at.Format("05.000"))
				}
			}
			mu.Unlock()
			samples.Add(1)
		}
	}()
	// A step lasts until the sampler has made three more decisions, so every phase is checked while it holds.
	step := func() {
		target := samples.Load() + 3
		for deadline := time.Now().Add(30 * time.Second); samples.Load() < target && time.Now().Before(deadline); {
			time.Sleep(time.Millisecond)
		}
		if samples.Load() < target {
			t.Fatal("the sampler made no decisions")
		}
	}
	step()
	// The next worker generation registers, then attaches while the old one still serves.
	f.exec(t, `UPDATE user_machines SET worker_generation=2 WHERE id=$1`, f.machine)
	step()
	request := f.request
	request.ProcessID, request.WorkerGeneration = "process_next", 2
	fresh := attach(request)
	if fresh.Binding.SessionID == old.Binding.SessionID {
		t.Fatal("the next worker reused the old carrier session")
	}
	next.Store(fresh.Binding.SessionID)
	// Linux test VM vm1-1a6479a4-124638: the edge had the tunnel route on the new carrier at once and was denied
	// there for 8 s until the server learned the carrier was up, so every request fell back to the old one.
	phase.Store(handoverBoth)
	step()
	// Native private access in the overlap gets the one decision of the carrier the edge still serves.
	privateWindow.Lock()
	f.exec(t, `UPDATE tunnels SET access_mode='private' WHERE id=$1`, lease)
	private, err := ingressprojection.SQLIngressSource{DB: f.database, Quota: openQuota{}}.RestrictedRoute(f.ctx, f.node, f.edge.ProcessEpoch, "private", leasedRoute, host)
	if err != nil || private.SessionID != old.Binding.SessionID {
		t.Fatalf("private decision in the handover overlap: session %q, %v; want %s", private.SessionID, err, old.Binding.SessionID)
	}
	f.exec(t, `UPDATE tunnels SET access_mode='public' WHERE id=$1`, lease)
	privateWindow.Unlock()
	// The new carrier is up at the edge.
	serve(fresh, false)
	step()
	// The edge observed the routes on the new carrier and sends every request there.
	serve(fresh, true)
	phase.Store(handoverNew)
	step()
	close(stop)
	<-finished
	if len(failures) != 0 || slowest > time.Second {
		t.Fatalf("handover: %d failed requests %v, slowest decision %v (want 0 and at most 1 s)", len(failures), failures, slowest)
	}
	f.request = request

	// The overlap is bounded, and revocation still wins over it.
	f.exec(t, `UPDATE user_machines SET revoked_at=now() WHERE id=$1`, f.machine)
	if got, err := authorized(); err != nil || len(got[leasedRoute])+len(got[tunnelRoute]) != 0 {
		t.Fatalf("a revoked machine's carriers are still authorized: %v, %v", got, err)
	}
	f.exec(t, `UPDATE user_machines SET revoked_at=NULL WHERE id=$1`, f.machine)
	f.exec(t, `UPDATE runtime_carrier_attachments SET previous_until=now() WHERE machine_id=$1`, f.machine)
	if got, err := authorized(); err != nil || got[leasedRoute][old.Binding.SessionID] || got[tunnelRoute][old.Binding.SessionID] || !got[leasedRoute][fresh.Binding.SessionID] || !got[tunnelRoute][fresh.Binding.SessionID] {
		t.Fatalf("after the overlap: %v, %v; want only the new carrier", got, err)
	}
	f.exec(t, `DELETE FROM tunnels WHERE id=$1`, lease)
}
