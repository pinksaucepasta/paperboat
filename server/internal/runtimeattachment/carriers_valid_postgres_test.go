package runtimeattachment

import (
	"fmt"
	"testing"
)

// runtime_carriers_valid answers an edge's whole set; runtime_carrier_valid is the definition for one route. They must
// agree for every condition that ends a carrier, and for both kinds of node.
func TestCarriersValidAgreesWithTheRowCheckOnPostgres(t *testing.T) {
	f := newAgentFixture(t, "setvalid")
	f.manage(t, f.node)
	f.carrier(t, f.node, "epoch_endpoint", true, "")
	agree := func(stage string, want bool) {
		t.Helper()
		for _, ready := range []bool{false, true} {
			var one, set bool
			if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT paperboat.runtime_carrier_valid($1,$2,$3,$4),$1 IN (SELECT paperboat.runtime_carriers_valid($2,$3,$4))`, f.route, f.node, "epoch_endpoint", ready).Scan(&one, &set); err != nil {
				t.Fatal(err)
			}
			if one != set {
				t.Errorf("%s (require_ready %v): the row check says %v, the set %v", stage, ready, one, set)
			}
			if !ready && one != want {
				t.Errorf("%s: valid = %v, want %v", stage, one, want)
			}
		}
	}
	agree("fresh", true)
	f.exec(t, `UPDATE runtime_carrier_attachments SET observed_at=now() WHERE route_id=$1`, f.route)
	agree("observed", true)
	team := dash(f.prefix) + "-team"
	f.exec(t, `INSERT INTO teams(team_id,owner_account,generation,display_name) VALUES($1,$2,1,'Set check')`, team, f.account)
	t.Cleanup(func() { _, _ = f.database.SQL().ExecContext(f.ctx, `DELETE FROM teams WHERE team_id=$1`, team) })
	for _, step := range []struct{ name, table, set, undo, key string }{
		{"free seat", "user_machines", "seat_state='released'", "seat_state='occupied'", f.machine},
		{"new installation", "user_machines", "installation_generation=2", "installation_generation=1", f.machine},
		{"new identity key", "user_machines", "public_identity_key='other'", "public_identity_key='" + f.key + "'", f.machine},
		{"suspended account", "users", "status='suspended'", "status='active'", f.account},
		{"disabled environment", "control_environments", "desired_state='suspended'", "desired_state='active'", f.env},
		{"new route revision", "control_routes", "desired_revision=desired_revision+1", "desired_revision=desired_revision-1", f.route},
		{"silent node", "control_tunnel_nodes", "last_heartbeat_at=now()-interval '31 seconds'", "last_heartbeat_at=now()", f.node},
		{"lapsed node", "control_tunnel_nodes", "registry_expires_at=now()", "registry_expires_at=now()+interval '1 hour'", f.node},
		{"restarted node", "control_tunnel_nodes", "process_epoch='epoch_new'", "process_epoch='epoch_endpoint'", f.node},
		{"drained node", "control_tunnel_nodes", "state='draining',ready=false,drain_deadline=now()", "state='ready',ready=true,drain_deadline=NULL", f.node},
		{"node for other accounts", "control_tunnel_nodes", "allowed_account_ids=ARRAY['someone']", "allowed_account_ids=NULL", f.node},
	} {
		if _, err := f.database.SQL().ExecContext(f.ctx, fmt.Sprintf(`UPDATE %s SET %s WHERE id=$1`, step.table, step.set), step.key); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		agree(step.name, false)
		if _, err := f.database.SQL().ExecContext(f.ctx, fmt.Sprintf(`UPDATE %s SET %s WHERE id=$1`, step.table, step.undo), step.key); err != nil {
			t.Fatalf("undo %s: %v", step.name, err)
		}
		agree("after "+step.name, true)
	}
	f.exec(t, `UPDATE control_tunnel_nodes SET state='draining',ready=false,drain_deadline=now()+interval '1 minute' WHERE id=$1`, f.node)
	agree("draining node", true)
	f.exec(t, `UPDATE control_tunnel_nodes SET state='ready',ready=true,drain_deadline=NULL WHERE id=$1`, f.node)
	f.exec(t, `UPDATE user_machines SET owner_team_id=$2 WHERE id=$1`, f.machine, team)
	agree("team machine", true)
	f.exec(t, `UPDATE teams SET suspended=true,suspended_at=now(),suspended_by=$2 WHERE team_id=$1`, team, f.account)
	agree("suspended team", false)
	f.exec(t, `UPDATE user_machines SET owner_team_id=NULL WHERE id=$1`, f.machine)
	f.exec(t, `UPDATE selfhost_installations SET scope_kind='account',scope_id=$2 WHERE node_id=$1`, f.node, f.account)
	agree("self-hosted node of a managed-only workspace", false)
	f.exec(t, `UPDATE selfhost_installations SET scope_kind='global',scope_id='global' WHERE node_id=$1`, f.node)
	agree("managed again", true)
	f.exec(t, `UPDATE user_machines SET revoked_at=now() WHERE id=$1`, f.machine)
	agree("ended machine", false)
}
