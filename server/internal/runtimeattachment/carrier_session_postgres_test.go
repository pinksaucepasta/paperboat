package runtimeattachment

import (
	"strings"
	"testing"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/server/internal/carrierauth"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

func TestCarrierSessionReplacementKeepsEndpointRouteOnPostgres(t *testing.T) {
	f := newAgentFixture(t, "epsession")
	ctx := f.ctx
	lease := f.prefix + "_session"
	host := strings.ReplaceAll(lease, "_", "-") + ".tunnel.example.test"
	leased := testutil.LeasedTunnel{ID: lease, Host: host}
	f.leaseRows(t, &leased)
	capable := []string{runtimewire.CapabilityEndpoints, runtimewire.CapabilityTunnelEndpoints}
	for _, edge := range []carrierauth.LeaseEdgeIdentity{f.edge, f.backupEdge} {
		if _, err := pull(f.service, ctx, edge, capable); err != nil {
			t.Fatal(err)
		}
	}
	request := f.request
	request.Capabilities = capable
	first, err := f.service.Attach(ctx, f.proof, request)
	if err != nil {
		t.Fatal(err)
	}
	f.registerLease(t, leased)
	f.exec(t, `UPDATE user_machines SET worker_generation=2 WHERE id=$1`, f.machine)
	request.ProcessID, request.WorkerGeneration = "process_next", 2
	second, err := f.service.Attach(ctx, f.proof, request)
	if err != nil {
		t.Fatal(err)
	}
	if second.Admission.Binding.SessionID == first.Admission.Binding.SessionID {
		t.Fatal("a new worker kept the carrier session")
	}
	var session string
	if err := f.database.Pool().QueryRow(ctx, `SELECT carrier_session_id FROM endpoint_edge_assignments WHERE route_id=$1 AND edge_node_id=$2 AND desired='active'`, leased.Route(), f.node).Scan(&session); err != nil {
		t.Fatal(err)
	}
	var carrier string
	if err := f.database.Pool().QueryRow(ctx, `SELECT session_id FROM runtime_carrier_attachments WHERE route_id=$1 AND edge_node_id=$2`, f.route, f.node).Scan(&carrier); err != nil || session != carrier {
		t.Fatalf("assignment session %s, carrier session %s, %v", session, carrier, err)
	}
}
