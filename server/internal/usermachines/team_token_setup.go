package usermachines

import (
	"context"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// teamTokenTeam is the team whose API token the request runs with, else "". A recipe places its machine itself.
func teamTokenTeam(ctx context.Context) string {
	if _, recipe := auth.RecipeFromContext(ctx); recipe {
		return ""
	}
	pin, _ := workspace.Pinned(ctx)
	return pin.TeamID
}

// pairingTokenTeam is the team whose API token made the install command, else "".
func pairingTokenTeam(pairing dbsqlc.UserMachinePairing) string {
	if !pairing.ByTeamToken {
		return ""
	}
	return pairing.WorkspaceTeamID.String
}

// refuseOutsideTokenTeamTx refuses team's token ("" is none) the setup of a machine outside the team.
func refuseOutsideTokenTeamTx(ctx context.Context, tx *db.Tx, account, team, machineID string) error {
	if team == "" {
		return nil
	}
	var here bool
	err := tx.QueryRow(ctx, `SELECT paperboat.workspace_sees_item($1,$2,'machine',$3)`, account, team, machineID).Scan(&here)
	if err == nil && !here {
		return workspace.ErrForbidden
	}
	return err
}

// mayAddToTokenTeamTx is whether account's token may add one more machine to its team. The right comes first: who has
// none learns neither the team's names nor how many machines it has.
func mayAddToTokenTeamTx(ctx context.Context, tx *db.Tx, account, team string) error {
	if err := teams.MayMoveMachineTx(ctx, tx, account, team); err != nil {
		return err
	}
	return planlimits.CheckTx(ctx, tx, planlimits.Scope{Team: team}, planlimits.Machines)
}

// giveToTokenTeamTx makes the machine that team's token just added the team's own, as moving one there does: the same
// people may do it, and its number and its name (alias, or the next free one) are the team's.
func giveToTokenTeamTx(ctx context.Context, tx *db.Tx, account, team string, machine dbsqlc.UserMachine, alias string, explicit bool) (dbsqlc.UserMachine, error) {
	if err := mayAddToTokenTeamTx(ctx, tx, account, team); err != nil {
		return machine, err
	}
	alias, err := allocateMachineAlias(ctx, tx.Queries(), "team:"+team, alias, explicit)
	if err != nil {
		return machine, err
	}
	if err := teams.TakeOverMachineTx(ctx, tx, account, team, machine.ID, alias); err != nil {
		return machine, err
	}
	return tx.Queries().GetUserMachineForUpdate(ctx, dbsqlc.GetUserMachineForUpdateParams{ID: machine.ID, UserID: account})
}
