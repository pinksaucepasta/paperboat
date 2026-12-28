package machineservices

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// publishedName is a published name as the activity log tells of it.
type publishedName struct{ id, scope, machine, name, kind string }

// recordService writes what actor did to a published name, in the change's transaction. A machine's service is in the
// machine's workspace and named with it; a workspace's name is in the selected workspace. Targets and addresses stay out.
func recordService(ctx context.Context, tx *sql.Tx, actor string, selected workspace.Scope, event string, n publishedName, changes ...audit.Change) error {
	home := "personal:" + actor
	if selected.TeamID != "" {
		home = "team:" + selected.TeamID
	}
	metadata := map[string]any{"name": n.name, "kind": n.kind}
	target := n.name
	if n.machine != "" {
		var owner, alias string
		if e := tx.QueryRowContext(ctx, `SELECT coalesce('team:'||owner_team_id,'personal:'||user_id),alias FROM paperboat.user_machines WHERE id=$1`, n.machine).Scan(&owner, &alias); e != nil {
			return e
		}
		metadata["machine_id"] = n.machine
		if n.scope == wire.ScopeMachine {
			home, target = owner, n.name+" on "+alias
		}
	}
	metadata["workspace"] = home
	for _, c := range changes {
		if c.Field == "address" { // the row says from where to where
			target = movedTarget(target, c.Before, c.After)
		}
	}
	return audit.WriteSQLTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: audit.ActorUser, EventType: event,
		ResourceType: "machine_service", ResourceID: n.id, TargetName: target, Metadata: metadata, Changes: audit.Changed(changes...)})
}

func movedTarget(name string, from, to any) string {
	return fmt.Sprintf("%s from %v to %v", name, from, to)
}

// recordFollowed writes that pb moved a published device to the address it answers at now. Nobody asked for it, so it
// is in the workspace of the name itself, with the publishing machine as the place.
func recordFollowed(ctx context.Context, tx *sql.Tx, id, from, to string) error {
	var name, machine, home string
	if e := tx.QueryRowContext(ctx, `SELECT n.name,n.machine_id,CASE WHEN n.scope='machine' THEN coalesce('team:'||m.owner_team_id,'personal:'||m.user_id)
 ELSE coalesce('team:'||n.owner_team_id,'personal:'||n.owner_account_id) END
 FROM paperboat.machine_port_names n JOIN paperboat.user_machines m ON m.id=n.machine_id WHERE n.id=$1`, id).Scan(&name, &machine, &home); e != nil {
		return e
	}
	return audit.WriteSQLTx(ctx, tx, audit.Event{ActorType: audit.ActorSystem, EventType: "service.followed", ResourceType: "machine_service", ResourceID: id,
		TargetName: movedTarget(name, from, to), Metadata: map[string]any{"name": name, "machine_id": machine, "workspace": home},
		Changes: []audit.Change{{Field: "address", Before: from, After: to}}})
}

// recordMachine writes what actor changed about how a machine is reached.
func recordMachine(ctx context.Context, tx *sql.Tx, actor, event, machine string, changes ...audit.Change) error {
	return audit.WriteSQLTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: audit.ActorUser, EventType: event,
		ResourceType: "user_machine", ResourceID: machine, Changes: audit.Changed(changes...)})
}

// publishedState is what publishing a name again can change, or "" when nothing holds the name.
func publishedState(ctx context.Context, tx *sql.Tx, actor string, selected workspace.Scope, in wire.ServicePublish) (state string, e error) {
	if in.Scope == wire.ScopeAllMachines {
		owner := actor
		if selected.TeamID != "" {
			owner = selected.TeamID
		}
		e = tx.QueryRowContext(ctx, `SELECT concat_ws(' ',port,ports,machine_id,scope) FROM paperboat.machine_port_names
 WHERE name=$1 AND scope='all_machines' AND coalesce(owner_team_id,owner_account_id)=$2`,
			in.Name, owner).Scan(&state)
	} else {
		e = tx.QueryRowContext(ctx, `SELECT concat_ws(' ',port,ports,machine_id,scope) FROM paperboat.machine_port_names
 WHERE name=$1 AND machine_id=$2 AND scope<>'all_machines' AND coalesce(device_id,network_id,'')=$3`,
			in.Name, in.MachineID, in.On).Scan(&state)
	}
	if machineServiceRowMissing(e) {
		return "", nil
	}
	return state, e
}
