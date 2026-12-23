package runtimeattachment

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/server/internal/carrierauth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
	"github.com/pinksaucepasta/paperboat/server/internal/privateaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
)

// PLAN 3a step 1: a tunnel endpoint is served over the agent's runtime carriers. Its route is
// assigned to every edge where the agent holds a carrier that can serve endpoints, and is sent
// only to an edge that can admit it; the edge's observation marks the assignment ready.
// agentFixture is an account with one enrolled machine, its runtime route and two edges: the
// agent side of the endpoint engine.
type agentFixture struct {
	database                                  *db.DB
	ctx                                       context.Context
	prefix, account, machine, env, route, key string
	node, backupNode                          string
	service                                   *Service
	proof                                     carrierauth.MachineProof
	request                                   runtimewire.Request
	edge, backupEdge                          carrierauth.LeaseEdgeIdentity
}

func (f *agentFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := f.database.SQL().ExecContext(f.ctx, query, args...); err != nil {
		t.Fatal(err)
	}
}

// lease creates a temporary tunnel of the fixture's machine and registers its endpoint.
func (f *agentFixture) lease(t *testing.T, l testutil.LeasedTunnel) {
	t.Helper()
	f.leaseRows(t, &l)
	f.registerLease(t, l)
}

func (f *agentFixture) leaseRows(t *testing.T, l *testutil.LeasedTunnel) {
	t.Helper()
	l.Account, l.Machine, l.Deadline = f.account, f.machine, time.Now().Add(10*time.Minute)
	l.Insert(t, f.database.SQL())
}

func (f *agentFixture) registerLease(t *testing.T, l testutil.LeasedTunnel) {
	t.Helper()
	if err := f.database.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		return endpoints.RegisterLeaseTx(ctx, tx, endpoints.Lease{TunnelID: l.ID, AccountID: f.account, AgentMachineID: f.machine, AccessMode: cmp.Or(l.AccessMode, "public"), Endpoint: "https://" + l.Host})
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *agentFixture) endLease(t *testing.T, id string) {
	t.Helper()
	if err := f.database.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		n, err := endpoints.EndLeasesTx(ctx, tx, []string{id}, "stopped", time.Now().UTC())
		if err == nil && n != 1 {
			err = fmt.Errorf("ended %d tunnels, want 1", n)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func newAgentFixture(t *testing.T, name string) *agentFixture {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err = db.Migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	prefix := name + "_" + strings.ReplaceAll(time.Now().UTC().Format("150405.000000000"), ".", "")
	f := &agentFixture{database: database, ctx: ctx, prefix: prefix, account: prefix + "_account", machine: prefix + "_machine", env: prefix + "_env", route: prefix + "_route", node: prefix + "_edge", backupNode: prefix + "_zbackup"}
	t.Cleanup(func() {
		for _, query := range []string{`DELETE FROM endpoints WHERE agent_machine_id=$1`, `DELETE FROM tunnels WHERE created_by_host_id=$1`, `DELETE FROM runtime_carrier_attachments WHERE machine_id=$1`} {
			_, _ = database.SQL().ExecContext(ctx, query, f.machine)
		}
		_, _ = database.SQL().ExecContext(ctx, `DELETE FROM control_routes WHERE id=$1`, f.route)
		_, _ = database.SQL().ExecContext(ctx, `DELETE FROM control_connector_generations WHERE environment_id=$1`, f.env)
		_, _ = database.SQL().ExecContext(ctx, `DELETE FROM user_machines WHERE id=$1`, f.machine)
		_, _ = database.SQL().ExecContext(ctx, `DELETE FROM control_environments WHERE id=$1`, f.env)
		_, _ = database.SQL().ExecContext(ctx, `DELETE FROM control_tunnel_nodes WHERE id IN ($1,$2)`, f.node, f.backupNode)
		_, _ = database.SQL().ExecContext(ctx, `DELETE FROM users WHERE id=$1`, f.account)
		database.Close()
	})
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f.key = base64.RawURLEncoding.EncodeToString(public)
	f.exec(t, `INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$2,'active')`, f.account, f.account+"@example.test")
	f.exec(t, `INSERT INTO control_environments(id,workspace_id,owner_user_id,desired_state) VALUES($1,$1,$2,'active')`, f.env, f.account)
	f.exec(t, `INSERT INTO user_machines (id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,public_identity_key,installation_generation,worker_generation,configured_capabilities) VALUES ($1,$2,$3,'endpoint-test','linux','amd64','/workspace','online','occupied',$4,1,1,ARRAY['terminal_host']::text[])`, f.machine, f.account, f.env, f.key)
	f.exec(t, `INSERT INTO control_routes(id,environment_id,kind,public_host,target_host,target_port) VALUES($1,$2,'runtime_https_wss',$3,'127.0.0.1',38080)`, f.route, f.env, f.machine+".runtime.example.test")
	f.exec(t, `INSERT INTO control_connector_generations(environment_id,machine_id,connector_id,generation,edge_pool,state) VALUES($1,$2,'runtime',1,'default','pending')`, f.env, f.machine)
	for _, n := range []struct{ id, epoch, region, domain, host, pin string }{
		{f.node, "epoch_endpoint", "first-region", "first-domain", "edge.example.test", "1"},
		{f.backupNode, "epoch_backup", "second-region", "second-domain", "backup.example.test", "2"},
	} {
		f.exec(t, `INSERT INTO control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,carrier_endpoint_host,carrier_endpoint_tcp_port,carrier_endpoint_quic_port,carrier_server_spki_sha256,carrier_server_certificate_chain_pem)
VALUES($1,'default','1.0',$2,'ready',true,now(),$3,$4,ARRAY['edge']::text[],ARRAY['http3','http2']::text[],0,now(),now()+interval '1 hour',$5,7272,7273,$6,'fixture certificate')`, n.id, n.epoch, n.region, n.domain, n.host, "sha256:"+strings.Repeat(n.pin, 64))
	}
	f.service = &Service{DB: database}
	f.proof = carrierauth.MachineProof{UserID: f.account, MachineID: f.machine, OperationID: "operation_endpoint", InstallationGeneration: 1}
	f.request = runtimewire.Request{OperationID: f.proof.OperationID, ProcessID: "process_endpoint", WorkerGeneration: 1, InstallationGeneration: 1, RuntimeListenPort: 48080}
	f.edge = carrierauth.LeaseEdgeIdentity{NodeID: f.node, ProcessEpoch: "epoch_endpoint"}
	f.backupEdge = carrierauth.LeaseEdgeIdentity{NodeID: f.backupNode, ProcessEpoch: "epoch_backup"}
	return f
}

func TestEndpointRoutesRideOnAgentRuntimeCarriersOnPostgres(t *testing.T) {
	f := newAgentFixture(t, "endpoint")
	database, ctx, prefix := f.database, f.ctx, f.prefix
	account, machine, node, backupNode := f.account, f.machine, f.node, f.backupNode
	lease := prefix + "_lease"
	endpoint := "lease_" + lease
	host := strings.ReplaceAll(prefix, "_", "-") + ".tunnel.example.test"
	exec := func(query string, args ...any) {
		t.Helper()
		f.exec(t, query, args...)
	}
	f.lease(t, testutil.LeasedTunnel{ID: lease, Host: host, Session: "owner_session_endpoint", AccessMode: "team"})
	service, proof, request, edge := f.service, f.proof, f.request, f.edge
	capable := []string{runtimewire.CapabilityEndpoints}
	assignments := func() map[string]string {
		t.Helper()
		rows, err := database.SQL().QueryContext(ctx, `SELECT edge_node_id,desired||'/'||observed_ready FROM endpoint_edge_assignments WHERE endpoint_id=$1`, endpoint)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var n, state string
			if err := rows.Scan(&n, &state); err != nil {
				t.Fatal(err)
			}
			out[n] = state
		}
		return out
	}

	readiness := endpoints.LeaseReadiness{DB: database}
	gate := func() error {
		return readiness.RequireLeaseAttachmentReady(ctx, account, lease, "operation_unused", machine, "owner_session_endpoint")
	}
	served := func() []string {
		t.Helper()
		rows, err := database.SQL().QueryContext(ctx, `SELECT edge_node_id||'/'||CASE WHEN origin_ready THEN 'ready' ELSE 'edge_ready' END FROM leased_tunnel_routes WHERE tunnel_id=$1 ORDER BY 1`, lease)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				t.Fatal(err)
			}
			out = append(out, v)
		}
		return out
	}

	// An agent that does not advertise endpoints gets no assignment and its temporary tunnels are not served.
	if _, err := service.Attach(ctx, proof, request); err != nil {
		t.Fatal(err)
	}
	if got := assignments(); len(got) != 0 {
		t.Fatalf("assignments for an agent without the endpoints capability: %v", got)
	}
	if err := gate(); !errors.Is(err, endpoints.ErrNotServing) {
		t.Fatalf("readiness of a temporary tunnel whose agent lacks the capability = %v, want not serving", err)
	}
	request.Capabilities = capable
	a, err := service.Attach(ctx, proof, request)
	if err != nil {
		t.Fatal(err)
	}
	if got := assignments(); len(got) != 2 || got[node] != "active/false" || got[backupNode] != "active/false" {
		t.Fatalf("assignments after capable attach = %v, want both edges active and unobserved", got)
	}
	// A temporary tunnel created while the agent already holds both carriers is assigned to both, the same assignments the full
	// reconcile derives, without running it (it read every live lease of the agent: F21-168).
	lease2, host2 := prefix+"_lease2", strings.ReplaceAll(prefix, "_", "-")+"-two.tunnel.example.test"
	f.lease(t, testutil.LeasedTunnel{ID: lease2, Host: host2, Session: "owner_session_endpoint", Target: "127.0.0.1:3001", AccessMode: "team"})
	endpoint2 := "lease_" + lease2
	generations := func() string {
		t.Helper()
		var out string
		if err := database.SQL().QueryRowContext(ctx, `SELECT coalesce(string_agg(endpoint_id||'/'||edge_node_id||'/'||desired||'/'||observed_ready||'/'||generation,',' ORDER BY endpoint_id,edge_node_id),'') FROM endpoint_edge_assignments WHERE endpoint_id IN ($1,$2)`, endpoint, endpoint2).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	afterCreate := generations()
	if want := 4; strings.Count(afterCreate, ",")+1 != want || !strings.Contains(afterCreate, endpoint2+"/"+node+"/active/false/") || !strings.Contains(afterCreate, endpoint2+"/"+backupNode+"/active/false/") {
		t.Fatalf("assignments after creating a temporary tunnel on a machine with two carriers = %s", afterCreate)
	}
	if err := database.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return endpoints.ReconcileAgentTx(ctx, tx, machine) }); err != nil {
		t.Fatal(err)
	}
	if afterReconcile := generations(); afterReconcile != afterCreate {
		t.Fatalf("the full reconcile changed what creating the temporary tunnel assigned:\n%s\n%s", afterCreate, afterReconcile)
	}
	exec(`DELETE FROM tunnels WHERE id=$1`, lease2)
	// No edge has advertised endpoints yet: nothing is served.
	if a.EndpointsServed {
		t.Fatal("endpoints served before any edge admitted them")
	}
	if err := gate(); !errors.Is(err, endpoints.ErrNotServing) {
		t.Fatalf("readiness before the edges admit endpoints = %v, want not serving", err)
	}
	backupEdge := f.backupEdge
	for _, e := range []carrierauth.LeaseEdgeIdentity{edge, backupEdge} {
		if _, err := service.Pull(ctx, e, capable); err != nil {
			t.Fatal(err)
		}
	}
	if a, err = service.Attach(ctx, proof, request); err != nil || !a.EndpointsServed {
		t.Fatalf("attachment after both edges admit endpoints: served=%v err=%v", a.EndpointsServed, err)
	}
	if err := gate(); !errors.Is(err, endpoints.ErrNotServing) {
		t.Fatalf("readiness before any edge observed the route = %v", err)
	}
	if got := served(); len(got) != 0 {
		t.Fatalf("unobserved route already served: %v", got)
	}
	// An edge that does not advertise endpoints gets only its runtime route.
	if values, err := service.Pull(ctx, edge, nil); err != nil || len(values) != 1 || values[0].RouteKind != runtimewire.RouteKind {
		t.Fatalf("pull from an edge without the endpoints capability = %+v, %v", values, err)
	}
	values, err := service.Pull(ctx, edge, capable)
	if err != nil || len(values) != 2 {
		t.Fatalf("capable pull = %d admissions, %v", len(values), err)
	}
	var endpointRoute runtimewire.Admission
	for _, v := range values {
		if v.EndpointID != "" {
			endpointRoute = v
		}
	}
	if endpointRoute.EndpointID != lease || endpointRoute.Hostname != host || endpointRoute.AccessMode != "team" || endpointRoute.RouteKind != runtimewire.TunnelRouteKind {
		t.Fatalf("endpoint admission = %+v", endpointRoute)
	}
	// Same carrier identity as the runtime route on this edge, its own route id.
	onEdge := carrierOn(t, a, edge.NodeID)
	if endpointRoute.Binding.SessionID != onEdge.Binding.SessionID || endpointRoute.Binding.TunnelID != onEdge.Binding.TunnelID || endpointRoute.Binding.RouteID != lease || endpointRoute.RouteRevision != endpointRoute.Binding.RouteGeneration {
		t.Fatalf("endpoint route does not ride on the runtime carrier: %+v vs %+v", endpointRoute.Binding, onEdge.Binding)
	}
	// The fast endpoint-only pull carries exactly the endpoint routes of the snapshot.
	if fast, err := service.PullEndpoints(ctx, edge, []string{runtimewire.CapabilityEndpoints}, "", "", 0); err != nil || !fast.Complete || fast.Admissions == nil || len(*fast.Admissions) != 1 || (*fast.Admissions)[0].EndpointID != lease || (*fast.Admissions)[0].Binding.RouteID != endpointRoute.Binding.RouteID {
		t.Fatalf("endpoint-only pull = %+v, %v", fast, err)
	}
	if _, err := service.Pull(ctx, edge, []string{"something_else"}); err != ErrInvalid {
		t.Fatalf("unknown edge capability accepted: %v", err)
	}
	observation := runtimewire.Observation{RouteID: endpointRoute.Binding.RouteID, SessionID: endpointRoute.Binding.SessionID, AttachmentGeneration: endpointRoute.AttachmentGeneration, Ready: true}
	runtimeObservation := runtimewire.Observation{RouteID: f.route, SessionID: onEdge.Binding.SessionID, AttachmentGeneration: onEdge.AttachmentGeneration, Ready: true}
	if err := service.Observe(ctx, edge, []runtimewire.Observation{runtimeObservation, observation}); err != nil {
		t.Fatal(err)
	}
	if got := assignments(); got[node] != "active/true" || got[backupNode] != "active/false" {
		t.Fatalf("assignments after the edge observed the route = %v", got)
	}
	// Edges repeat observations every few seconds and agents re-attach every ~25 s: unchanged ones leave the
	// assignments untouched (PLAN 3b idle writes).
	assignmentVersions := func() string {
		t.Helper()
		var v string
		if err := database.SQL().QueryRowContext(ctx, `SELECT string_agg(edge_node_id||'='||xmin::text, ',' ORDER BY edge_node_id) FROM endpoint_edge_assignments WHERE endpoint_id=$1`, endpoint).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	observedVersions := assignmentVersions()
	for range 3 {
		if err := service.Observe(ctx, edge, []runtimewire.Observation{runtimeObservation, observation}); err != nil {
			t.Fatal(err)
		}
		if _, err := service.Attach(ctx, proof, request); err != nil {
			t.Fatal(err)
		}
	}
	if after := assignmentVersions(); after != observedVersions {
		t.Fatalf("unchanged observations and attachments rewrote the assignments: %s -> %s", observedVersions, after)
	}
	// The carrier to the edge goes down (a host restart, Linux test VM 2026-10-26): the route is not ready
	// there even while the edge still reports it ready, and is ready again once the carrier is back.
	down := runtimeObservation
	down.Ready = false
	// The edge is told, so it reports the route again.
	var unsaved StaleObservations
	if err := service.Observe(ctx, edge, []runtimewire.Observation{down, observation}); !errors.As(err, &unsaved) || !slices.Equal(unsaved.Routes, []string{observation.RouteID}) {
		t.Fatalf("a ready route on a lost carrier: %v, want it named as not stored", err)
	}
	if got := assignments(); got[node] != "active/false" {
		t.Fatalf("route on a carrier that is down = %v, want not ready", got)
	}
	if err := service.Observe(ctx, edge, []runtimewire.Observation{observation, runtimeObservation}); err != nil {
		t.Fatal(err)
	}
	if got := assignments(); got[node] != "active/true" {
		t.Fatalf("route after its carrier is back = %v, want ready", got)
	}
	// The edge's report of a ready carrier marks it ever ready (migration 528); the other edge never reported one.
	everReady := func(edgeNode string) bool {
		t.Helper()
		var v bool
		if err := database.SQL().QueryRowContext(ctx, `SELECT ever_ready FROM runtime_carrier_attachments WHERE machine_id=$1 AND edge_node_id=$2`, f.machine, edgeNode).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if !everReady(node) || everReady(backupNode) {
		t.Fatalf("ever_ready after reports = %v/%v, want true/false", everReady(node), everReady(backupNode))
	}
	// An endpoint route's readiness never rests on observed_at alone: with the edge's heartbeat stale the route
	// is not served even though its observation is fresh (migration 188).
	if got := served(); len(got) == 0 {
		t.Fatal("observed route not served")
	}
	exec(`UPDATE control_tunnel_nodes SET last_heartbeat_at=now()-interval '45 seconds' WHERE id=$1`, node)
	if got := served(); len(got) != 0 {
		t.Fatalf("a route on an edge with a stale heartbeat is still served: %v", got)
	}
	exec(`UPDATE control_tunnel_nodes SET last_heartbeat_at=now() WHERE id=$1`, node)
	// Served only where observed: DNS and browser access can never name the unobserved edge.
	if got := served(); len(got) != 1 || got[0] != node+"/edge_ready" {
		t.Fatalf("routes = %v, want only %s/edge_ready", got, node)
	}
	// Ready means every live edge holding the route serves it (paperboat.endpoint_route_ready, the tunnels' rule):
	// both edges answer the wildcard name and do not forward, so one serving edge is not ready.
	if err := gate(); !errors.Is(err, endpoints.ErrNotServing) {
		t.Fatalf("readiness with one of two live edges serving = %v, want not serving", err)
	}
	// The machine's carrier is up on both edges and the second has not observed the route yet: not ready (525).
	exec(`UPDATE runtime_carrier_attachments SET ready=true WHERE machine_id=$1`, f.machine)
	if err := gate(); !errors.Is(err, endpoints.ErrNotServing) {
		t.Fatalf("readiness with both carriers up and one edge serving = %v, want not serving", err)
	}
	// The second edge's carrier is still connecting (inside the attach window): still waited for (migration 526).
	exec(`UPDATE runtime_carrier_attachments SET ready=false WHERE machine_id=$1 AND edge_node_id=$2`, f.machine, backupNode)
	if err := gate(); !errors.Is(err, endpoints.ErrNotServing) {
		t.Fatalf("readiness with the second carrier still attaching = %v, want not serving", err)
	}
	// The machine never reached the second edge (firewalled: its carrier row exists but never came up past the
	// attach window): that edge does not hold readiness back, the reachable one serves (F2, support_f5af40d7).
	exec(`UPDATE runtime_carrier_attachments SET attached_at=now()-interval '1 minute' WHERE machine_id=$1 AND edge_node_id=$2`, f.machine, backupNode)
	if err := gate(); err != nil {
		t.Fatalf("readiness waited for an edge the machine never reached: %v", err)
	}
	// An edge whose carrier was ready and then dropped (a flap or reconnect on the same admission keeps attached_at)
	// is still waited for past the window: it answers 404/502 until it serves again (migration 528).
	exec(`UPDATE runtime_carrier_attachments SET ever_ready=true WHERE machine_id=$1 AND edge_node_id=$2`, f.machine, backupNode)
	if err := gate(); !errors.Is(err, endpoints.ErrNotServing) {
		t.Fatalf("readiness with a once-ready edge reconnecting = %v, want not serving", err)
	}
	// The attach window runs on the database clock: a caller whose clock is a minute ahead must not close the
	// window of a carrier that has only just been assigned.
	exec(`UPDATE runtime_carrier_attachments SET ever_ready=false,attached_at=now() WHERE machine_id=$1 AND edge_node_id=$2`, f.machine, backupNode)
	var skewedReady bool
	if err := database.SQL().QueryRowContext(ctx, `SELECT paperboat.endpoint_route_ready(er.id,now()+interval '1 minute',true) FROM endpoint_routes er WHERE er.id=$1`, lease).Scan(&skewedReady); err != nil {
		t.Fatal(err)
	}
	if skewedReady {
		t.Fatal("an app clock a minute ahead closed the attach window of a just-assigned carrier")
	}
	exec(`UPDATE runtime_carrier_attachments SET attached_at=now()-interval '1 minute' WHERE machine_id=$1 AND edge_node_id=$2`, f.machine, backupNode)
	// No carrier up anywhere past the window (no edge counts): not ready, never vacuously ready.
	// (A carrier going down clears its routes' observed_ready, as Observe does.)
	exec(`UPDATE runtime_carrier_attachments SET ready=false,attached_at=now()-interval '1 minute' WHERE machine_id=$1`, f.machine)
	exec(`UPDATE endpoint_edge_assignments SET observed_ready=false WHERE route_id=$1`, lease)
	if err := gate(); !errors.Is(err, endpoints.ErrNotServing) {
		t.Fatalf("readiness with no carrier up = %v, want not serving", err)
	}
	exec(`UPDATE runtime_carrier_attachments SET ready=true,attached_at=now() WHERE machine_id=$1`, f.machine)
	exec(`UPDATE endpoint_edge_assignments SET observed_ready=true,observed_at=now() WHERE route_id=$1 AND edge_node_id=$2`, lease, node)
	exec(`UPDATE control_tunnel_nodes SET drain_deadline=now()+interval '1 hour' WHERE id=$1`, backupNode)
	if err := gate(); err != nil {
		t.Fatalf("readiness waited for a draining edge: %v", err)
	}
	exec(`UPDATE control_tunnel_nodes SET drain_deadline=NULL WHERE id=$1`, backupNode)
	exec(`UPDATE endpoint_edge_assignments SET observed_ready=true,observed_at=now() WHERE endpoint_id=$1 AND edge_node_id=$2`, endpoint, backupNode)
	if err := gate(); err != nil {
		t.Fatalf("readiness with every live edge serving = %v", err)
	}
	exec(`UPDATE endpoint_edge_assignments SET observed_ready=false WHERE endpoint_id=$1 AND edge_node_id=$2`, endpoint, backupNode)
	exec(`UPDATE tunnel_leases SET origin_state='ready',ready_at=now() WHERE tunnel_id=$1`, lease)
	if got := served(); len(got) != 1 || got[0] != node+"/ready" {
		t.Fatalf("routes after origin ready = %v", got)
	}
	// The app stopping does not withdraw the route: the temporary tunnel shows origin_unavailable, not a
	// pending route ("connecting"), and the app's health stays in origin_state.
	exec(`UPDATE tunnel_leases SET origin_state='down' WHERE tunnel_id=$1`, lease)
	if got := served(); len(got) != 1 || got[0] != node+"/ready" {
		t.Fatalf("routes while the app is down = %v, want %s/ready", got, node)
	}
	exec(`UPDATE tunnel_leases SET origin_state='ready' WHERE tunnel_id=$1`, lease)
	// A managed temporary tunnel's route is pending until EVERY live edge serves it: the wildcard answers with all of them
	// and edges do not forward, so a visitor may land on any live edge.
	store, err := tunnelstore.New(database)
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE control_tunnel_nodes SET public_ingress_ipv4='192.0.2.10',public_ingress_verified_at=now() WHERE id=$1`, node)
	exec(`UPDATE control_tunnel_nodes SET public_ingress_ipv4='192.0.2.11',public_ingress_verified_at=now(),last_heartbeat_at=now() WHERE id=$1`, backupNode)
	pending := func() bool {
		t.Helper()
		record, err := store.GetTunnelLeaseV1(ctx, account, lease)
		if err != nil {
			t.Fatal(err)
		}
		return record.ManagedRoutePending
	}
	// The list's pending flag and the readiness gate read one rule (paperboat.endpoint_route_ready): they must agree.
	agree := func(want bool, why string) {
		t.Helper()
		if got := pending(); got != want {
			t.Fatalf("%s: pending = %v, want %v", why, got, want)
		}
		if err := gate(); (err == nil) == want {
			t.Fatalf("%s: readiness gate = %v disagrees with pending = %v", why, err, want)
		}
	}
	agree(true, "a temporary tunnel served by one of two live edges")
	exec(`UPDATE endpoint_edge_assignments SET observed_ready=true,observed_at=now() WHERE endpoint_id=$1 AND edge_node_id=$2`, endpoint, backupNode)
	agree(false, "a temporary tunnel served by every live edge")
	// A private temporary tunnel served by both edges has one route row per edge; the grant for the edge the
	// agent's carrier is on must bind that edge's row, never the other one (macOS: wrong_route, 2026-11-05).
	resolver, err := privateaccess.NewLeaseRouteResolver(database)
	if err != nil {
		t.Fatal(err)
	}
	for _, edge := range []carrierauth.LeaseEdgeIdentity{f.edge, f.backupEdge} {
		for attempt := 0; attempt < 20; attempt++ { // the pair has no row order; repeat so a wrong pick shows
			binding, err := resolver.ResolvePrivate(ctx, privateaccess.Lookup{AccountID: account, Edge: privateaccess.EdgeIdentity{NodeID: edge.NodeID, ProcessEpoch: edge.ProcessEpoch},
				Request: privateaccess.Request{ResourceKind: privateaccess.ResourceTunnel, ResourceID: lease, RouteID: lease, OperationID: lease}})
			if err != nil || binding.EdgeNodeID != edge.NodeID || binding.EdgeProcessEpoch != edge.ProcessEpoch {
				t.Fatalf("private temporary tunnel binding for edge %s = %+v, %v; want that edge's own route", edge.NodeID, binding, err)
			}
		}
	}
	exec(`UPDATE endpoint_edge_assignments SET observed_ready=false WHERE endpoint_id=$1 AND edge_node_id=$2`, endpoint, backupNode)
	exec(`UPDATE control_tunnel_nodes SET drain_deadline=now()+interval '1 hour' WHERE id=$1`, backupNode)
	agree(false, "a drained edge")
	exec(`UPDATE control_tunnel_nodes SET drain_deadline=NULL WHERE id=$1`, backupNode)
	// A customer's own edge never serves a managed temporary tunnel, so it is not waited for: a self-hosted edge that is
	// live and does not hold the route must not keep every managed temporary tunnel "connecting" (staging 2026-11-16,
	// F21-168: two live edges of another account's pool held a managed temporary tunnel pending forever).
	agree(true, "setup: the unserved live edge")
	exec(`INSERT INTO selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete) VALUES($1,$2,$3,$3,'fixture','customer edge','tunnel','account',$4,$1,true)`, prefix+"_customer_edge", backupNode, []byte(strings.Repeat("k", 32)), prefix+"_other_account")
	agree(false, "a customer's self-hosted edge that does not serve the route")
	exec(`DELETE FROM selfhost_installations WHERE id=$1`, prefix+"_customer_edge")
	// The owner's native `pb preview inspect` gets its inspector network scope from a temporary tunnel served
	// as an endpoint route (it read only the legacy attachments, so the dial was refused).
	cli, credential := prefix+"_cli", prefix+"_inspector"
	exec(`INSERT INTO cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,$1,'endpoint test','desktop','test',ARRAY['machines:connect'],'active',now(),now())`, cli, account)
	exec(`INSERT INTO inspector_credentials(credential_id,token_hash,account_id,owner_account_id,resource_kind,resource_id,route_id,action,resource_generation,route_generation,target_generation,issued_at,expires_at,native_cli_session_id,native_machine_id,native_machine_generation)
SELECT $1::text,sha256(convert_to($1::text,'UTF8')),$2,$2,'tunnel',$3,'rte_'||$3||'_default','inspect',t.generation,r.generation,r.generation,now(),now()+interval '5 minutes',$4,$5,1 FROM tunnels t JOIN tunnel_routes r ON r.tunnel_id=t.id WHERE t.id=$3::text`, credential, account, lease, cli, machine)
	admitted := func() bool {
		t.Helper()
		var n int
		if err := database.SQL().QueryRowContext(ctx, `SELECT count(*) FROM inspector_native_admissions WHERE credential_id=$1`, credential).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	if !admitted() {
		t.Fatal("native inspector credential for a temporary tunnel has no network admission")
	}
	// A new name or access mode of the tunnel does not cut an open inspector; the end of its lease does.
	exec(`UPDATE tunnels SET generation=generation+1 WHERE id=$1`, lease)
	if !admitted() {
		t.Fatal("a change of the tunnel cut its open inspector")
	}
	exec(`UPDATE tunnel_leases SET lease_deadline=now()-interval '1 second' WHERE tunnel_id=$1`, lease)
	if admitted() {
		t.Fatal("inspector admission outlived the lease")
	}
	exec(`UPDATE tunnel_leases SET lease_deadline=now()+interval '1 hour' WHERE tunnel_id=$1`, lease)
	// Edge bandwidth on the endpoint route is attributed to the temporary tunnel (the projection found temporary tunnels
	// only through the legacy attachments).
	usage := prefix + "_usage"
	t.Cleanup(func() {
		_, _ = database.SQL().ExecContext(context.Background(), `DELETE FROM bandwidth_events WHERE operation=bandwidth_key('edge:'||$1)`, usage)
	})
	exec(`SELECT record_edge_bandwidth($1,'personal:'||$2,NULL,$3,$4,x.route_generation,'egress',4096,now(),now()+interval '1 second') FROM leased_tunnel_routes x WHERE x.tunnel_id=$4`, usage, account, node, lease)
	var attributed string
	if err := database.SQL().QueryRowContext(ctx, `SELECT resource_kind||'/'||resource_id||'/'||machine_id FROM bandwidth_events JOIN bandwidth_paths ON id=path_id WHERE operation=bandwidth_key('edge:'||$1)`, usage).Scan(&attributed); err != nil || attributed != "tunnel/"+lease+"/"+machine {
		t.Fatalf("endpoint-route bandwidth attributed as %q, %v; want tunnel/%s/%s", attributed, err, lease, machine)
	}
	exec(`UPDATE endpoint_edge_assignments SET observed_at=now()-interval '1 day' WHERE endpoint_id=$1`, endpoint)
	if got := served(); len(got) == 0 {
		t.Fatal("a route whose state did not change for a day is not served")
	}
	exec(`UPDATE control_tunnel_nodes SET carriers_reported_at=now()-interval '121 seconds' WHERE id=$1`, node)
	if got := served(); len(got) != 0 {
		t.Fatalf("a route the edge stopped observing is still served: %v", got)
	}
	if err := service.Observe(ctx, edge, nil); err != nil { // nothing changed, but the edge still reports
		t.Fatal(err)
	}
	if got := served(); len(got) == 0 {
		t.Fatal("an edge that reports again does not serve its route")
	}
	// A stale endpoint observation is named without failing the runtime observation beside it.
	stale := observation
	stale.AttachmentGeneration++
	if err := service.Observe(ctx, edge, []runtimewire.Observation{stale, runtimeObservation}); !errors.As(err, &unsaved) || !slices.Equal(unsaved.Routes, []string{stale.RouteID}) {
		t.Fatalf("stale endpoint observation: %v, want it named", err)
	}
	// Renewal by the same worker keeps the assignment and its observation.
	if _, err := service.Attach(ctx, proof, request); err != nil {
		t.Fatal(err)
	}
	if got := assignments(); got[node] != "active/true" {
		t.Fatalf("renewal reset a ready assignment: %v", got)
	}
	// The lease ends: the route leaves the edge snapshot at once and the next reconcile removes it.
	f.endLease(t, lease)
	if values, err := service.Pull(ctx, edge, capable); err != nil || len(values) != 1 {
		t.Fatalf("stopped temporary tunnel still pulled: %d, %v", len(values), err)
	}
	if _, err := service.Attach(ctx, proof, request); err != nil {
		t.Fatal(err)
	}
	if got := assignments(); got[node] != "removed/false" || got[backupNode] != "removed/false" {
		t.Fatalf("assignments after the lease ended = %v", got)
	}
}
