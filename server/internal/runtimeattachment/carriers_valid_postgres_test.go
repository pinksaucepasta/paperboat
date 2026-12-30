package runtimeattachment

import "testing"

// runtime_carriers_valid answers an edge's whole set; runtime_carrier_valid is the definition for one route. They must
// agree for every condition that ends a carrier, and for both kinds of node. Every step is rolled back.
func TestCarriersValidAgreesWithTheRowCheckOnPostgres(t *testing.T) {
	f := newAgentFixture(t, "setvalid")
	f.manage(t, f.node)
	f.carrier(t, f.node, "epoch_endpoint", true, "")
	team, owner := dash(f.prefix)+"-team", f.prefix+"_teamowner"
	f.exec(t, `INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, owner)
	f.exec(t, `INSERT INTO teams(team_id,owner_account,generation,display_name) VALUES($1,$2,1,'Set check')`, team, owner)
	t.Cleanup(func() {
		_, _ = f.database.SQL().ExecContext(f.ctx, `DELETE FROM teams WHERE team_id=$1`, team)
		_, _ = f.database.SQL().ExecContext(f.ctx, `DELETE FROM users WHERE id=$1`, owner)
	})
	machine, node, teamMachine := " WHERE id='"+f.machine+"'", " WHERE id='"+f.node+"'", "UPDATE user_machines SET owner_team_id='"+team+"' WHERE id='"+f.machine+"'"
	for _, step := range []struct {
		name    string
		changes []string
		valid   bool
	}{
		{"unchanged", nil, true},
		{"edge that stopped reporting", []string{"UPDATE control_tunnel_nodes SET carriers_reported_at=now()-interval '121 seconds'" + node}, true},
		{"free seat", []string{"UPDATE user_machines SET seat_state='released'" + machine}, false},
		{"new installation", []string{"UPDATE user_machines SET installation_generation=2" + machine}, false},
		{"new identity key", []string{"UPDATE user_machines SET public_identity_key=repeat('k',43)" + machine}, false},
		{"ended machine", []string{"UPDATE user_machines SET revoked_at=now()" + machine}, false},
		{"suspended account", []string{"UPDATE users SET status='suspended' WHERE id='" + f.account + "'"}, false},
		{"disabled environment", []string{"UPDATE control_environments SET desired_state='suspended' WHERE id='" + f.env + "'"}, false},
		{"new route revision", []string{"UPDATE control_routes SET desired_revision=desired_revision+1 WHERE id='" + f.route + "'"}, false},
		{"silent node", []string{"UPDATE control_tunnel_nodes SET last_heartbeat_at=now()-interval '31 seconds'" + node}, false},
		{"lapsed node", []string{"UPDATE control_tunnel_nodes SET registry_expires_at=now()" + node}, false},
		{"restarted node", []string{"UPDATE control_tunnel_nodes SET process_epoch='epoch_new'" + node}, false},
		{"draining node", []string{"UPDATE control_tunnel_nodes SET state='draining',ready=false,drain_deadline=now()+interval '1 minute'" + node}, true},
		{"drained node", []string{"UPDATE control_tunnel_nodes SET state='draining',ready=false,drain_deadline=now()" + node}, false},
		{"node for other accounts", []string{"UPDATE control_tunnel_nodes SET allowed_account_ids=ARRAY['someone']" + node}, false},
		{"team machine", []string{teamMachine}, true},
		{"team machine whose enroller's account ended", []string{teamMachine, "UPDATE users SET status='deleted' WHERE id='" + f.account + "'"}, true},
		{"team machine on a node for its team's owner", []string{teamMachine, "UPDATE control_tunnel_nodes SET allowed_account_ids=ARRAY['" + owner + "']" + node}, true},
		{"team machine on a node for who enrolled it", []string{teamMachine, "UPDATE control_tunnel_nodes SET allowed_account_ids=ARRAY['" + f.account + "']" + node}, false},
		{"suspended team", []string{teamMachine, "UPDATE teams SET suspended=true,suspended_at=now(),suspended_by='" + f.account + "' WHERE team_id='" + team + "'"}, false},
		{"self-hosted node of a managed-only workspace", []string{"UPDATE selfhost_installations SET scope_kind='account',scope_id='" + f.account + "' WHERE node_id='" + f.node + "'"}, false},
	} {
		t.Run(step.name, func(t *testing.T) {
			tx, err := f.database.SQL().BeginTx(f.ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			for _, change := range step.changes {
				if _, err := tx.ExecContext(f.ctx, change); err != nil {
					t.Fatal(err)
				}
			}
			for _, ready := range []bool{false, true} {
				var one, set, named, other, current bool
				if err := tx.QueryRowContext(f.ctx, `SELECT paperboat.runtime_carrier_valid($1,$2,$3,$4),$1 IN (SELECT paperboat.runtime_carriers_valid($2,$3,$4)),
 $1 IN (SELECT paperboat.runtime_carriers_valid($2,$3,$4,ARRAY[$5,'another'])),$1 IN (SELECT paperboat.runtime_carriers_valid($2,$3,$4,ARRAY['another'])),paperboat.runtime_carrier_current($1,$4)`,
					f.route, f.node, "epoch_endpoint", ready, f.machine).Scan(&one, &set, &named, &other, &current); err != nil {
					t.Fatal(err)
				}
				if one != set || one != current {
					t.Errorf("require_ready %v: the row check says %v, the set %v, the route's own %v", ready, one, set, current)
				}
				if named != one || other {
					t.Errorf("require_ready %v: the row check says %v, the set for its machine %v, for another machine %v", ready, one, named, other)
				}
				if !ready && one != step.valid {
					t.Errorf("valid = %v, want %v", one, step.valid)
				}
			}
		})
	}
}
