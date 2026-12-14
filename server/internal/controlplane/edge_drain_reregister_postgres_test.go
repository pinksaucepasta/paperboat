package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/nodedrain"
)

// A drained edge that registers again stays drained until a resume, both while the drain's grace runs and after it
// ended (ReconcileExpiredDrains leaves the node offline with the deadline set). The registration is accepted (a refusal
// made the edge exit and restart until resume), its heartbeats too, and none of them makes it ready or clears the
// deadline; a resume brings the same process back on its next heartbeat.
func TestEdgeDrainSurvivesReregistration(t *testing.T) {
	for _, kind := range []string{"global", "account", "unmanaged"} {
		t.Run(kind, func(t *testing.T) {
			f := newDrainHeartbeatFixture(t)
			ctx := t.Context()
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := f.store.SQL().ExecContext(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			}
			region := "region_" + f.node
			exec(`UPDATE paperboat.control_tunnel_nodes SET edge_pool=$1,region=$2,endpoint_host='edge.example.test',endpoint_tcp_port=7272,endpoint_quic_port=7273,tls_spki_sha256=decode(repeat('ab',32),'hex'),carrier_server_spki_sha256='sha256:'||repeat('ab',32) WHERE id=$1`, f.node, region)
			t.Cleanup(func() {
				_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.selfhost_installations WHERE node_id=$1`, f.node)
				_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.operator_regions WHERE id=$1`, region)
			})
			exec(`INSERT INTO paperboat.operator_regions(id,display_name) VALUES($1,'Drain test')`, region)
			// A global installation is a managed node (managed_node_authority is a view over them).
			if kind != "unmanaged" {
				scope := map[string]string{"global": "global", "account": "account_" + f.node}[kind]
				exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete) VALUES($1,$1,decode(md5($1)||md5($1),'hex'),decode(md5($1)||md5($1),'hex'),'test','drain fixture','tunnel',$2,$3,$1,true)`, f.node, kind, scope)
			}
			register := func(epoch string) error {
				registration := edgeNodeRegistration{NodeID: f.node, EdgePool: f.node, Protocol: "1.0", ProcessEpoch: epoch}
				registration.Endpoint.Host, registration.Endpoint.TCPPort, registration.Endpoint.QUICPort = "edge.example.test", 7272, 7273
				return f.service.RegisterNode(ctx, registration)
			}
			if err := register("before_drain"); err != nil {
				t.Fatalf("registration before any drain: %v", err)
			}
			f.drain(false)
			_, _, want := f.row()
			heartbeat := func(epoch string) *int64 {
				t.Helper()
				deadline, err := f.service.Heartbeat(ctx, edgeNodeObservation{NodeID: f.node, ProcessEpoch: epoch, Ready: true, At: time.Now()})
				if err != nil {
					t.Fatalf("%s: heartbeat: %v", epoch, err)
				}
				return deadline
			}
			kept := func(epoch, wantState string, announced bool) {
				t.Helper()
				if err := register(epoch); err != nil {
					t.Fatalf("%s: registration of a drained edge: %v, want accepted", epoch, err)
				}
				for range 2 {
					if got := heartbeat(epoch); (got != nil) != announced {
						t.Errorf("%s: heartbeat answered deadline %v, want announced=%v", epoch, got, announced)
					}
					if state, ready, deadline := f.row(); state != wantState || ready || deadline == nil || !deadline.Equal(*want) {
						t.Fatalf("%s: drain lost: state=%s ready=%v deadline=%v, want %s until %v", epoch, state, ready, deadline, wantState, want)
					}
				}
			}
			kept("during_grace", "draining", true)

			exec(`UPDATE paperboat.control_tunnel_nodes SET drain_deadline=now()-interval '1 second' WHERE id=$1`, f.node)
			_, _, want = f.row()
			if _, err := f.service.ReconcileExpiredDrains(ctx, time.Now(), 500); err != nil {
				t.Fatal(err)
			}
			if state, _, _ := f.row(); state != "offline" {
				t.Fatalf("expired drain left state %s", state)
			}
			kept("after_expiry", "offline", false)

			if err := f.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return nodedrain.Resume(ctx, tx, f.node) }); err != nil {
				t.Fatal(err)
			}
			// The same process, no restart: its next heartbeat makes it ready.
			if got := heartbeat("after_expiry"); got != nil {
				t.Fatalf("a resumed edge was told a deadline: %d", *got)
			}
			if state, ready, deadline := f.row(); state != "ready" || !ready || deadline != nil {
				t.Fatalf("after resume: state=%s ready=%v deadline=%v", state, ready, deadline)
			}
			// A node offline without a drain (lost heartbeats) still has to register again first.
			exec(`UPDATE paperboat.control_tunnel_nodes SET state='offline',ready=false WHERE id=$1`, f.node)
			if _, err := f.service.Heartbeat(ctx, edgeNodeObservation{NodeID: f.node, ProcessEpoch: "after_expiry", Ready: true, At: time.Now()}); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("heartbeat of an offline, undrained node: %v, want refused", err)
			}
		})
	}
}

// A managed edge the control plane holds out (retired, region disabled, or enrolled with another endpoint) is refused at
// register with 409 node_observation_stale, never 503 control_unavailable: the edge backs off a refusal to hourly.
func TestEdgeRegisterRefusalIsConflict(t *testing.T) {
	for _, refusal := range []string{"retired", "region_disabled", "endpoint_changed"} {
		t.Run(refusal, func(t *testing.T) {
			f := newDrainHeartbeatFixture(t)
			ctx := t.Context()
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := f.store.SQL().ExecContext(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			}
			region := "region_" + f.node
			exec(`UPDATE paperboat.control_tunnel_nodes SET edge_pool=$1,region=$2,endpoint_host='edge.example.test',endpoint_tcp_port=7272,endpoint_quic_port=7273,tls_spki_sha256=decode(repeat('ab',32),'hex'),carrier_server_spki_sha256='sha256:'||repeat('ab',32) WHERE id=$1`, f.node, region)
			t.Cleanup(func() {
				_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.selfhost_installations WHERE node_id=$1`, f.node)
				_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.operator_regions WHERE id=$1`, region)
			})
			exec(`INSERT INTO paperboat.operator_regions(id,display_name) VALUES($1,'Refusal test')`, region)
			exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete) VALUES($1,$1,decode(md5($1)||md5($1),'hex'),decode(md5($1)||md5($1),'hex'),'test','refusal fixture','tunnel','global','global',$1,true)`, f.node)
			registration := edgeNodeRegistration{NodeID: f.node, EdgePool: f.node, Protocol: "1.0", ProcessEpoch: "epoch_" + refusal}
			registration.Endpoint.Host, registration.Endpoint.TCPPort, registration.Endpoint.QUICPort = "edge.example.test", 7272, 7273
			if err := f.service.RegisterNode(ctx, registration); err != nil {
				t.Fatalf("registration of an enrolled node: %v", err)
			}
			switch refusal {
			case "retired":
				exec(`UPDATE paperboat.control_tunnel_nodes SET state='retired',ready=false WHERE id=$1`, f.node)
			case "region_disabled":
				exec(`UPDATE paperboat.operator_regions SET enabled=false WHERE id=$1`, region)
			case "endpoint_changed":
				registration.Endpoint.Host = "moved.example.test"
			}
			body, err := json.Marshal(registration)
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, "/v1/nodes/register", bytes.NewReader(body)).WithContext(ctx)
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			f.service.handleRegister(response, request)
			var envelope struct {
				Code      string `json:"code"`
				Retryable bool   `json:"retryable"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || response.Code != http.StatusConflict || envelope.Code != "node_observation_stale" || envelope.Retryable {
				t.Fatalf("refused registration answered %d %s (%v), want 409 node_observation_stale, not retryable", response.Code, response.Body.Bytes(), err)
			}
		})
	}
}
