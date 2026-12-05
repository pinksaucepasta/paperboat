package usermachines

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// A machine without a runtime route is "no edge for this account" only when no edge node could carry its route (the same
// node test runtime_carrier_current applies); with such an edge its carrier is simply not attached yet.
func TestFileTransferDescriptorNamesMissingEdgeForAccountPostgres(t *testing.T) {
	f, _, _ := newWorkspaceDescriptorFixture(t)
	f.service.policy.RouteReconnectGrace = time.Millisecond
	ctx := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	edges := `(SELECT edge_node_id FROM paperboat.control_connector_generations WHERE machine_id=$1)`
	exec(`UPDATE paperboat.control_routes SET desired_state='detached' WHERE environment_id=(SELECT environment_id FROM paperboat.user_machines WHERE id=$1) AND kind='runtime_https_wss'`, f.machine)
	descriptor := func() error {
		_, err := f.service.FileTransferDescriptorForRequest(ctx, f.account, f.machine, f.machine, "self-cli", "", "", "", TransferIntent{Mode: "automatic", DeclaredBytes: 1})
		return err
	}
	team := sql.NullString{String: f.teamOne, Valid: true}
	noRoute := func(team sql.NullString) error { return f.service.noRouteError(ctx, f.account, team) }
	if err := descriptor(); errors.Is(err, ErrNoEdgeForAccount) || !errors.Is(err, ErrProvisioningUnavailable) {
		t.Fatalf("with an eligible edge the missing route is a provisioning gap, got %v", err)
	}
	// A team machine whose enroller left the team is still served by the team's edge: the carrier never asked for membership.
	exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, f.teamOne, f.account)
	if err := noRoute(team); !errors.Is(err, ErrProvisioningUnavailable) {
		t.Fatalf("an eligible edge serves a team machine whose enroller left, got %v", err)
	}
	// An edge allow-listed for the requester serves; one allow-listed for someone else does not.
	exec(`UPDATE paperboat.control_tunnel_nodes SET allowed_account_ids=ARRAY[$2::text] WHERE id IN `+edges, f.machine, f.account)
	if err := noRoute(sql.NullString{}); !errors.Is(err, ErrProvisioningUnavailable) {
		t.Fatalf("an edge allow-listed for the requester serves, got %v", err)
	}
	exec(`UPDATE paperboat.control_tunnel_nodes SET allowed_account_ids=ARRAY['someone-else'] WHERE id IN `+edges, f.machine)
	if err := noRoute(sql.NullString{}); !errors.Is(err, ErrNoEdgeForAccount) {
		t.Fatalf("an edge allow-listed for another account does not serve, got %v", err)
	}
	exec(`UPDATE paperboat.control_tunnel_nodes SET allowed_account_ids=NULL WHERE id IN `+edges, f.machine)
	// Flagged ready but silent for longer than the carrier's 30 s heartbeat gate: it serves nobody.
	exec(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now()-interval '5 minutes' WHERE id IN `+edges, f.machine)
	if err := descriptor(); !errors.Is(err, ErrNoEdgeForAccount) {
		t.Fatalf("a heartbeat-dead edge must not count as serving, got %v", err)
	}
	exec(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now() WHERE id IN `+edges, f.machine)
	// A team-owned machine with an eligible edge is a provisioning gap, read from the machine's own owner_team_id.
	exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, f.machine, f.teamOne)
	if err := descriptor(); errors.Is(err, ErrNoEdgeForAccount) {
		t.Fatalf("a team-owned machine with an eligible edge is not missing an edge, got %v", err)
	}
	exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, f.machine)
	exec(`UPDATE paperboat.control_tunnel_nodes SET ready=false WHERE id IN `+edges, f.machine)
	if err := descriptor(); !errors.Is(err, ErrNoEdgeForAccount) {
		t.Fatalf("with no ready edge the descriptor must name the missing edge, got %v", err)
	}
	// The account's own self-hosted edge, enrolled and ready, but its pool still managed-only: no managed edge, so none serves.
	own := "own_edge_" + f.suffix
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM paperboat.selfhost_installations WHERE id=$1`, `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`} {
			if _, err := f.store.SQL().ExecContext(context.Background(), q, own); err != nil {
				t.Error(err)
			}
		}
	})
	exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,roles,transports,registry_expires_at,region,failure_domain,capacity_observed_at) VALUES($1,'development','1.0','epoch_own',$2,true,now(),ARRAY['edge'],ARRAY['http2','http3'],now()+interval '1 hour','own-region','own-domain',now())`, own, "ready")
	exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete) VALUES($1,$1,decode(md5($1)||md5($1),'hex'),sha256(convert_to($1::text,'UTF8')),'encrypted','own edge','tunnel','account',$2,$1,true)`, own, f.account)
	if err := descriptor(); !errors.Is(err, ErrNoEdgeForAccount) {
		t.Fatalf("a self-hosted edge on a managed-only pool serves nobody, got %v", err)
	}
	// Pool set to self-hosted-only: the carrier test accepts the customer edge (it carries tunnels and previews), but the
	// runtime route is carried only by a managed edge, so sends still have none.
	t.Cleanup(func() {
		if _, err := f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.selfhost_pool_policies WHERE scope_kind='account' AND scope_id=$1`, f.account); err != nil {
			t.Error(err)
		}
	})
	exec(`UPDATE paperboat.control_tunnel_nodes SET tls_spki_sha256=decode(md5($1)||md5($1),'hex') WHERE id=$1`, own)
	exec(`INSERT INTO paperboat.selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) VALUES('account',$1,'tunnel','self-hosted-only',ARRAY[$2]::text[])`, f.account, own)
	var carries bool
	if err := f.store.SQL().QueryRowContext(ctx, `SELECT paperboat.node_serves_runtime_carrier($1,$2,NULL)`, own, f.account).Scan(&carries); err != nil || !carries {
		t.Fatalf("the carrier test must accept the account's own edge here (carries=%v err=%v)", carries, err)
	}
	if err := descriptor(); !errors.Is(err, ErrNoEdgeForAccount) {
		t.Fatalf("a customer edge never carries the runtime route, got %v", err)
	}
}

// An exec/ssh descriptor for a machine with no route says which of the two it is: no edge for the account (409
// no_edge_for_account) or a carrier not attached yet (machine_not_ready).
func TestExecDescriptorNamesMissingEdgeForAccountPostgres(t *testing.T) {
	f, source, _ := newWorkspaceDescriptorFixture(t)
	f.service.policy.RouteReconnectGrace = time.Millisecond
	ctx := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	if _, err := f.store.SQL().ExecContext(ctx, `UPDATE paperboat.control_routes SET desired_state='detached' WHERE environment_id=(SELECT environment_id FROM paperboat.user_machines WHERE id=$1) AND kind='runtime_https_wss'`, f.machine); err != nil {
		t.Fatal(err)
	}
	exec := func(operation string) error {
		_, err := f.service.ExecDescriptor(ctx, f.account, source, f.machine, "self-cli", operation, false)
		return err
	}
	if err := exec("operation_noedge_a_" + f.suffix); !errors.Is(err, ErrMachineCapabilityUnavailable) || errors.Is(err, ErrNoEdgeForAccount) {
		t.Fatalf("with an eligible edge a missing route is machine_not_ready, got %v", err)
	}
	if _, err := f.store.SQL().ExecContext(ctx, `UPDATE paperboat.control_tunnel_nodes SET ready=false WHERE id IN(SELECT edge_node_id FROM paperboat.control_connector_generations WHERE machine_id=$1)`, f.machine); err != nil {
		t.Fatal(err)
	}
	if err := exec("operation_noedge_b_" + f.suffix); !errors.Is(err, ErrNoEdgeForAccount) {
		t.Fatalf("with no edge for the account exec must say so, got %v", err)
	}
}
