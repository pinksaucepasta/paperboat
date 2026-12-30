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

// serviceHome is the selected workspace as the activity log writes it.
func serviceHome(actor string, selected workspace.Scope) string {
	if selected.TeamID != "" {
		return "team:" + selected.TeamID
	}
	return "personal:" + actor
}

// recordService writes what actor did to a published name, in the change's transaction and the selected workspace. A
// machine's service is named with its machine. Targets and addresses stay out.
func recordService(ctx context.Context, tx *sql.Tx, actor string, selected workspace.Scope, event string, n publishedName, changes ...audit.Change) error {
	metadata := map[string]any{"name": n.name, "kind": n.kind, "workspace": serviceHome(actor, selected)}
	target := n.name
	if n.machine != "" {
		var alias string
		if e := tx.QueryRowContext(ctx, `SELECT alias FROM paperboat.user_machines WHERE id=$1`, n.machine).Scan(&alias); e != nil {
			return e
		}
		metadata["machine_id"] = n.machine
		if n.scope == wire.ScopeMachine {
			target = n.name + " on " + alias
		}
	}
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
	if e := tx.QueryRowContext(ctx, `SELECT name,machine_id,coalesce('team:'||owner_team_id,'personal:'||owner_account_id) FROM paperboat.machine_port_names WHERE id=$1`, id).Scan(&name, &machine, &home); e != nil {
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

// recordFrontDesk writes a changed front desk in the workspace it is of.
func recordFrontDesk(ctx context.Context, tx *sql.Tx, actor string, selected workspace.Scope, machine string, before, after wire.FrontDesk) error {
	var alias string
	if e := tx.QueryRowContext(ctx, `SELECT alias FROM paperboat.user_machines WHERE id=$1`, machine).Scan(&alias); e != nil {
		return e
	}
	return audit.WriteSQLTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: audit.ActorUser, EventType: "machine.front_desk_changed",
		ResourceType: "machine_service", ResourceID: machine, TargetName: alias, Metadata: map[string]any{"machine_id": machine, "workspace": serviceHome(actor, selected)},
		Changes: audit.Changed(audit.Change{Field: "port", Before: before.Port, After: after.Port}, audit.Change{Field: "scheme", Before: before.Scheme, After: after.Scheme})})
}

// publishedStates is, by service, what publishing in's name again can change.
func publishedStates(ctx context.Context, tx *sql.Tx, actor string, selected workspace.Scope, in wire.ServicePublish) (map[string]string, error) {
	rows, e := tx.QueryContext(ctx, `SELECT id,concat_ws(' ',scope,port,ports,machine_id) FROM paperboat.machine_port_names n
 WHERE name=$3 AND (scope='all_machines' OR machine_id=$4) AND `+inWorkspace, actor, selected.TeamID, in.Name, in.MachineID)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	states := map[string]string{}
	for rows.Next() {
		var id, state string
		if e = rows.Scan(&id, &state); e != nil {
			return nil, e
		}
		states[id] = state
	}
	return states, rows.Err()
}
