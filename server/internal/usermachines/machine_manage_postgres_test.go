package usermachines

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// machine_manage: somebody who is no admin looks after a machine the team owns. They see it, rename it, change its icon,
// keep it awake and update it, and nothing that gives them or others access comes with it.
func TestMachineManagePostgres(t *testing.T) {
	f := newWorkspaceMachineFixture(t)
	mate := addTeammate(t, f)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(f.ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	exec(`DELETE FROM team_resource_bindings WHERE resource_id=$1 AND team_id=$2`, f.machine, f.teamTwo)
	exec(`UPDATE user_machines SET alias='box',owner_team_id=$2 WHERE id=$1`, f.machine, f.teamOne)
	save := func(rules string) {
		t.Helper()
		service := teams.NewService(f.store)
		cur, err := service.Policy(f.ctx, f.account, f.teamOne, 0)
		if err != nil {
			t.Fatal(err)
		}
		in := teams.PolicySaveRequest{ExpectedVersion: cur.Version, Policy: `{"groups": {"group:it": ["user:` + mate + `@invalid.test"]}, "tags": {"tag:lab": ["machine:box"]}, "rules": [` + rules + `]}`}
		_, err = service.SavePolicy(f.ctx, f.account, f.teamOne, in)
		var changes *teams.PolicyUnconfirmedError
		if errors.As(err, &changes) {
			in.Confirm = changes.Confirm
			_, err = service.SavePolicy(f.ctx, f.account, f.teamOne, in)
		}
		if err != nil {
			t.Fatalf("%s: %v", rules, err)
		}
	}
	round := 0
	check := func(when, account string, want bool) {
		t.Helper()
		round++
		key := "machine-manage-" + string(rune('a'+round)) + f.suffix
		var version int64
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT availability_desired_version FROM user_machines WHERE id=$1`, f.machine).Scan(&version); err != nil {
			t.Fatal(err)
		}
		_, rename := f.service.Rename(f.ctx, account, f.machine, "box")
		_, icon := f.service.SetDeviceType(f.ctx, account, f.machine, "")
		_, awake := f.service.SetAvailabilityPolicy(f.ctx, account, f.machine, key, "keep_awake", version)
		_, _, updates := f.service.ListMaintenanceApprovals(f.ctx, account, f.machine, InventoryOptions{Limit: 5})
		approval, update := f.service.RequestMaintenanceApproval(f.ctx, account, f.machine, key, "update", "2026.12.31", "", 0)
		_, sees := f.service.Get(f.ctx, account, f.machine)
		for what, err := range map[string]error{"rename": rename, "icon": icon, "keep awake": awake, "read updates": updates, "update": update, "see it": sees} {
			if want && err != nil || !want && !errors.Is(err, ErrNotFound) {
				t.Errorf("%s: %s: %v, want allowed %v", when, what, err, want)
			}
		}
		if want {
			if _, err := f.service.DecideMaintenanceApproval(f.ctx, account, f.machine, approval.ID, "approved"); err != nil {
				t.Errorf("%s: approve the update: %v", when, err)
			}
			if _, err := f.store.Queries().ConsumeUserMachineMaintenanceApproval(f.ctx, dbsqlc.ConsumeUserMachineMaintenanceApprovalParams{ID: approval.ID, UserMachineID: f.machine}); err != nil {
				t.Errorf("%s: the machine does not take the update: %v", when, err)
			}
		}
		items, _, _, err := f.service.ListInventory(f.ctx, account, InventoryOptions{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if listed := slices.ContainsFunc(items, func(m UserMachine) bool { return m.ID == f.machine && m.CanMaintain && m.Reach == nil }); listed != want {
			t.Errorf("%s: listed to look after: %v, want %v", when, listed, want)
		}
	}

	save("")
	check("no rule", mate, false)
	save(`{"src": ["user:` + mate + `@invalid.test"], "dst": ["machine:*"], "allow": ["*"]}`)
	if m, err := f.service.Get(f.ctx, mate, f.machine); err != nil || m.CanMaintain {
		t.Errorf(`"*" holds machine_manage: %v %v`, m.CanMaintain, err)
	}
	save(`{"src": ["group:it"], "dst": ["tag:lab"], "allow": ["machine_manage"]}`)
	check("machine_manage by tag", mate, true)

	// An approved update waits while the team's plan is over, and runs again with it.
	ended, err := f.service.RequestMaintenanceApproval(f.ctx, mate, f.machine, "machine-manage-ended"+f.suffix, "update", "2026.12.31", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.DecideMaintenanceApproval(f.ctx, mate, f.machine, ended.ID, "approved"); err != nil {
		t.Fatal(err)
	}
	take := func() error {
		_, err := f.store.Queries().ConsumeUserMachineMaintenanceApproval(f.ctx, dbsqlc.ConsumeUserMachineMaintenanceApprovalParams{ID: ended.ID, UserMachineID: f.machine})
		return err
	}
	exec(`UPDATE billing_workspaces SET state='canceled' WHERE team_id=$1`, f.teamOne)
	if err := take(); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("the machine takes an update approved with machine_manage in an unpaid team: %v", err)
	}
	exec(`UPDATE billing_workspaces SET state='active' WHERE team_id=$1`, f.teamOne)
	if err := take(); err != nil {
		t.Errorf("the machine does not take the update once the plan runs again: %v", err)
	}

	// What gives access stays with the owner and admins.
	m, err := f.service.Get(f.ctx, mate, f.machine)
	if err != nil || m.CanManage || len(m.Permissions) != 0 {
		t.Errorf("machine_manage gives manage %v, permissions %v (%v)", m.CanManage, m.Permissions, err)
	}
	if err := f.service.CanManageInbox(f.ctx, mate, f.machine); !errors.Is(err, ErrNotFound) {
		t.Errorf("machine_manage reads the Inbox: %v", err)
	}
	if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		q := tx.Queries()
		_, install := q.GetUserMachineForUpdate(ctx, dbsqlc.GetUserMachineForUpdateParams{ID: f.machine, UserID: mate})
		_, recover := q.GetManagedUserMachine(ctx, dbsqlc.GetManagedUserMachineParams{ID: f.machine, UserID: mate})
		_, remove := q.GetUserMachineForRemoval(ctx, dbsqlc.GetUserMachineForRemovalParams{ID: f.machine, UserID: mate})
		_, control := q.GetOwnedActiveUserMachineForControl(ctx, dbsqlc.GetOwnedActiveUserMachineForControlParams{ID: f.machine, UserID: mate})
		for what, err := range map[string]error{"install again": install, "recover": recover, "remove": remove, "control": control} {
			if !errors.Is(err, sql.ErrNoRows) {
				t.Errorf("machine_manage may %s: %v", what, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Renaming takes nothing over: rules are stored by ID, and the file shows the new names.
	exec(`INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,owner_team_id) VALUES($1,$2,$1,'spare','linux','amd64','/workspace','online','occupied',true,$3)`, f.machine+"b", f.account, f.teamOne)
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM machine_port_names WHERE machine_id=$1`, `DELETE FROM team_resource_bindings WHERE resource_id=$1`, `DELETE FROM user_machines WHERE id=$1`} {
			if _, err := f.store.SQL().ExecContext(context.Background(), q, f.machine+"b"); err != nil {
				t.Error(err)
			}
		}
	})
	exec(`INSERT INTO team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation) VALUES($1,'machine',$2,$3,true,1) ON CONFLICT DO NOTHING`, f.teamOne, f.machine+"b", f.account)
	exec(`INSERT INTO machine_port_names(id,scope,owner_team_id,name,machine_id,created_by,kind,port) VALUES($1||'db','machine',$2,'db',$1,$3,'port',5432),($1||'app','machine',$2,'app',$1,$3,'port',22)`, f.machine+"b", f.teamOne, f.account)
	save(`{"src": ["group:it"], "dst": ["machine:*"], "allow": ["machine_manage"]}, {"src": ["group:it"], "dst": ["machine:spare"], "allow": ["exec"]}, {"src": ["group:it"], "dst": ["service:spare/db"], "allow": ["private_access"]}`)
	for _, step := range [][2]string{{f.machine + "b", "old"}, {f.machine, "spare"}} {
		if _, err := f.service.Rename(f.ctx, mate, step[0], step[1]); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE machine_port_names SET name='db2' WHERE id=$1`, f.machine+"bdb")
	exec(`UPDATE machine_port_names SET name='db' WHERE id=$1`, f.machine+"bapp")
	policies := teams.NewService(f.store)
	file, err := policies.Policy(f.ctx, f.account, f.teamOne, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policies.SavePolicy(f.ctx, f.account, f.teamOne, teams.PolicySaveRequest{ExpectedVersion: file.Version, Policy: file.Policy + "\n"}); err != nil {
		t.Fatalf("save after the renames: %v", err)
	}
	var targets []string
	rows, err := f.store.SQL().QueryContext(f.ctx, `SELECT DISTINCT r.target_id FROM workspace_policy_rules r JOIN workspace_policies w ON w.id=r.policy_id WHERE w.team_id=$1 AND r.action IN ('exec','private_access') ORDER BY 1`, f.teamOne)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		targets = append(targets, id)
	}
	if err := rows.Err(); err != nil || !slices.Equal(targets, []string{f.machine + "b", f.machine + "bdb"}) {
		t.Errorf("after two machines and two services swapped names the rules are for %v (%v)", targets, err)
	}
	if _, err := f.service.Rename(f.ctx, f.account, f.machine, "box"); err != nil {
		t.Fatal(err)
	}

	save(`{"src": ["group:it"], "dst": ["machine:*"], "allow": ["machine_manage"]}, {"src": ["*"], "dst": ["machine:box"], "deny": ["machine_manage"]}`)
	check("a deny", mate, false)
	check("a deny, the owner", f.account, true)

	save(`{"src": ["*"], "dst": ["machine:*"], "allow": ["machine_manage"]}`)
	exec(`UPDATE teams SET suspended=true,suspended_at=now(),suspended_by=owner_account WHERE team_id=$1`, f.teamOne)
	check("a suspended team", mate, false)
	exec(`UPDATE teams SET suspended=false,suspended_at=NULL,suspended_by=NULL WHERE team_id=$1`, f.teamOne)
	exec(`UPDATE user_machines SET owner_team_id=NULL WHERE id=$1`, f.machine)
	check("a member's own machine", mate, false)
}
