package runtimeattachment

import (
	"errors"
	"strings"
	"testing"
	"time"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

// Before, every attachment rewrote its two carrier
// attachments (a new admission deadline), its edge placement and its latency samples (~1,500 row versions an
// hour per idle machine on staging, PLAN 3b). Now an unchanged attachment returns the stored admission while it
// has more than half its lifetime left, and a similar latency or the same placement is not rewritten; a
// changed sample or an admission past half its lifetime is.
func TestUnchangedAttachmentWritesNoRowsOnPostgres(t *testing.T) {
	f := newAgentFixture(t, "idlewrites")
	xmins := func() string {
		t.Helper()
		var x string
		if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT
 coalesce((SELECT string_agg(edge_node_id||'='||xmin::text, ',' ORDER BY edge_node_id) FROM runtime_carrier_attachments WHERE route_id=$1),'')||' '||
 coalesce((SELECT xmin::text FROM machine_edge_placements WHERE machine_id=$2),'-')||' '||
 coalesce((SELECT string_agg(node_id||'='||xmin::text, ',' ORDER BY node_id) FROM machine_node_latency WHERE machine_id=$2),'-')`, f.route, f.machine).Scan(&x); err != nil {
			t.Fatal(err)
		}
		return x
	}
	request := f.request
	request.EdgePreference = &runtimewire.EdgePreference{PrimaryNodeID: f.node, PrimaryProcessEpoch: f.edge.ProcessEpoch, SecondaryNodeID: f.backupNode, SecondaryProcessEpoch: f.backupEdge.ProcessEpoch}
	request.EdgeLatency = []runtimewire.EdgeLatency{{NodeID: f.node, ProcessEpoch: f.edge.ProcessEpoch, RTTMilliseconds: 40}}
	before := time.Now()
	first, err := f.service.Attach(f.ctx, f.proof, request)
	if err != nil {
		t.Fatal(err)
	}
	assertLifetime := func(a runtimewire.Admission, before time.Time) {
		t.Helper()
		// Deadlines have second precision; include that truncation in the lower bound.
		if a.ExpiresAt.Before(before.Truncate(time.Second).Add(10*time.Minute)) || a.ExpiresAt.After(time.Now().Add(10*time.Minute)) {
			t.Fatalf("carrier admission deadline = %s; want a ten-minute lifetime", a.ExpiresAt)
		}
	}
	assertLifetime(first.Admission, before)
	if first.Backup == nil {
		t.Fatal("missing backup admission")
	}
	assertLifetime(*first.Backup, before)
	pulled, err := pull(f.service, f.ctx, f.edge, nil)
	if err != nil || len(pulled) != 1 {
		t.Fatalf("pull admissions = %d, err = %v", len(pulled), err)
	}
	assertLifetime(pulled[0], before)
	// The first attachment learns the candidates; the second one reports against them.
	second, err := f.service.Attach(f.ctx, f.proof, request)
	if err != nil {
		t.Fatal(err)
	}
	stored := xmins()
	if strings.Contains(stored, "-") {
		t.Fatalf("fixture did not store a placement and a latency sample: %s", stored)
	}
	request.EdgeLatency[0].RTTMilliseconds = 42 // within 5 ms: the same measurement
	for range 3 {
		again, err := f.service.Attach(f.ctx, f.proof, request)
		if err != nil {
			t.Fatal(err)
		}
		if !again.Admission.ExpiresAt.Equal(second.Admission.ExpiresAt) || again.Admission.AttachmentGeneration != first.Admission.AttachmentGeneration {
			t.Fatalf("an unchanged attachment changed its admission: %+v -> %+v", second.Admission, again.Admission)
		}
	}
	if after := xmins(); after != stored {
		t.Fatalf("3 unchanged attachments rewrote rows:\n before %s\n after  %s", stored, after)
	}

	request.EdgeLatency[0].RTTMilliseconds = 90
	if _, err := f.service.Attach(f.ctx, f.proof, request); err != nil {
		t.Fatal(err)
	}
	if after := xmins(); after == stored {
		t.Fatal("a changed latency sample was not written")
	}

	// The machine's first check after a renewal comes with 5 to 6 of the 10 minutes left: it renews, so no second one follows.
	f.exec(t, `UPDATE runtime_carrier_attachments SET expires_at=now()+interval '5 minutes 55 seconds' WHERE route_id=$1`, f.route)
	before = time.Now()
	early, err := f.service.Attach(f.ctx, f.proof, request)
	if err != nil {
		t.Fatal(err)
	}
	assertLifetime(early.Admission, before)

	// Age the stored admissions to two minutes remaining.
	f.exec(t, `UPDATE runtime_carrier_attachments SET expires_at=date_trunc('second',now())+interval '2 minutes',
 admission=jsonb_set(admission,'{expires_at}',to_jsonb(date_trunc('second',now())+interval '2 minutes')) WHERE route_id=$1`, f.route)
	renewable := xmins()
	before = time.Now()
	renewed, err := f.service.Attach(f.ctx, f.proof, request)
	if err != nil {
		t.Fatal(err)
	}
	assertLifetime(renewed.Admission, before)
	if renewed.Admission.Binding.SessionID != second.Admission.Binding.SessionID || renewed.Admission.AttachmentGeneration != second.Admission.AttachmentGeneration {
		t.Fatal("renewing an unchanged binding replaced its carrier session or generation")
	}
	if after := xmins(); after == renewable {
		t.Fatal("an admission past half its lifetime was not renewed")
	}
	// The renewal moved the deadline alone: the stored admission is as it was, and every answer has the new deadline.
	var narrow bool
	if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT bool_and((admission->>'expires_at')::timestamptz<now()+interval '3 minutes' AND expires_at>now()+interval '9 minutes') FROM runtime_carrier_attachments WHERE route_id=$1`, f.route).Scan(&narrow); err != nil || !narrow {
		t.Fatalf("a renewal rewrote the stored admission (or no deadline): %v %v", narrow, err)
	}
	renewable = xmins()
	again, err := f.service.Attach(f.ctx, f.proof, request)
	if err != nil || !again.Admission.ExpiresAt.Equal(renewed.Admission.ExpiresAt) || xmins() != renewable {
		t.Fatalf("a renewed attachment was written again: %+v %v", again.Admission, err)
	}
	if pulled, err = pull(f.service, f.ctx, f.edge, nil); err != nil || len(pulled) != 1 {
		t.Fatalf("pull after the renewal = %d, err = %v", len(pulled), err)
	}
	assertLifetime(pulled[0], before)
}

// A carrier that is up has nothing to renew: hours after its admission the attachment writes nothing and lets the machine ask
// rarely, and the route on it stays valid. Its deadline counts again from the moment the edge reports it down.
func TestConnectedCarrierNeedsNoRenewalOnPostgres(t *testing.T) {
	f := newAgentFixture(t, "connected")
	a, err := f.service.Attach(f.ctx, f.proof, f.request)
	if err != nil {
		t.Fatal(err)
	}
	carrier := carrierOn(t, a, f.node)
	report := func(ready bool) {
		t.Helper()
		if err := f.service.Observe(f.ctx, f.edge, []runtimewire.Observation{{RouteID: f.route, SessionID: carrier.Binding.SessionID, AttachmentGeneration: carrier.AttachmentGeneration, Ready: ready}}); err != nil {
			t.Fatal(err)
		}
	}
	remaining := func() time.Duration {
		t.Helper()
		var deadline time.Time
		if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT expires_at FROM runtime_carrier_attachments WHERE route_id=$1 AND edge_node_id=$2`, f.route, f.node).Scan(&deadline); err != nil {
			t.Fatal(err)
		}
		return time.Until(deadline)
	}
	report(true)
	if remaining() < 24*time.Hour {
		t.Fatalf("a connected carrier still ends in %v", remaining())
	}
	again, err := f.service.Attach(f.ctx, f.proof, f.request)
	if err != nil || time.Until(carrierOn(t, again, f.node).ExpiresAt) < 24*time.Hour || carrierOn(t, again, f.node).Binding.SessionID != carrier.Binding.SessionID {
		t.Fatalf("the attachment of a connected carrier = %+v, %v", again, err)
	}
	// An attachment that rewrites the row (other capabilities) keeps the connected carrier's deadline.
	changed := f.request
	changed.Capabilities = []string{runtimewire.CapabilityEndpoints}
	if _, err := f.service.Attach(f.ctx, f.proof, changed); err != nil || remaining() < 24*time.Hour {
		t.Fatalf("a rewritten connected carrier ends in %v: %v", remaining(), err)
	}
	if pulled, err := pull(f.service, f.ctx, f.edge, nil); err != nil || len(pulled) != 1 || time.Until(pulled[0].ExpiresAt) > 10*time.Minute {
		t.Fatalf("the edge's own deadline must stay short: %+v %v", pulled, err)
	}
	report(false)
	if remaining() > 10*time.Minute || remaining() < 9*time.Minute {
		t.Fatalf("a carrier that went down can come back for %v, want ten minutes", remaining())
	}
}

// A ready carrier counts while its edge reports its carriers (within 2 minutes) and sends heartbeats; its own row is
// written only when it changes.
func TestCarrierReadinessNeedsAReportingEdgeOnPostgres(t *testing.T) {
	f := newAgentFixture(t, "readiness")
	a, err := f.service.Attach(f.ctx, f.proof, f.request)
	if err != nil {
		t.Fatal(err)
	}
	report := []runtimewire.Observation{{RouteID: f.route, SessionID: carrierOn(t, a, f.node).Binding.SessionID, AttachmentGeneration: carrierOn(t, a, f.node).AttachmentGeneration, Ready: true}}
	if err := f.service.Observe(f.ctx, f.edge, report); err != nil {
		t.Fatal(err)
	}
	valid := func() bool {
		t.Helper()
		var ok bool
		if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT paperboat.runtime_carrier_valid($1,$2,$3,true)`, f.route, f.node, f.edge.ProcessEpoch).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	reported := func(age string) {
		t.Helper()
		f.exec(t, `UPDATE control_tunnel_nodes SET carriers_reported_at=now()-$2::interval WHERE id=$1`, f.node, age)
	}
	f.exec(t, `UPDATE runtime_carrier_attachments SET observed_at=now()-interval '1 hour' WHERE route_id=$1 AND edge_node_id=$2`, f.route, f.node)
	reported("90 seconds")
	if !valid() {
		t.Fatal("a carrier ready for an hour on an edge that reported 90 s ago is not valid")
	}
	f.exec(t, `UPDATE control_tunnel_nodes SET last_heartbeat_at=now()-interval '45 seconds' WHERE id=$1`, f.node)
	if valid() {
		t.Fatal("a carrier of an edge with a stale heartbeat is still valid")
	}
	f.exec(t, `UPDATE control_tunnel_nodes SET last_heartbeat_at=now() WHERE id=$1`, f.node)
	reported("130 seconds")
	if valid() {
		t.Fatal("a carrier is still valid 130 s after its edge's last report")
	}
	var before, after string
	version := func(out *string) {
		t.Helper()
		if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT xmin::text FROM runtime_carrier_attachments WHERE route_id=$1 AND edge_node_id=$2`, f.route, f.node).Scan(out); err != nil {
			t.Fatal(err)
		}
	}
	version(&before)
	other := f.edge
	other.ProcessEpoch = "epoch_of_an_earlier_process"
	if err := f.service.Observe(f.ctx, other, report); !errors.Is(err, ErrStale) || valid() {
		t.Fatalf("a report of an earlier edge process renewed the carriers: %v", err)
	}
	if err := f.service.Observe(f.ctx, f.edge, report); err != nil || !valid() {
		t.Fatalf("the edge's next report did not make its carrier count again: %v", err)
	}
	if version(&after); after != before {
		t.Fatal("an unchanged carrier was written again")
	}
	f.exec(t, `UPDATE user_machines SET revoked_at=now() WHERE id=$1`, f.machine)
	if err := f.service.Observe(f.ctx, f.edge, report); err != nil || valid() {
		t.Fatalf("the carrier of a revoked machine still counts: %v", err)
	}
}
