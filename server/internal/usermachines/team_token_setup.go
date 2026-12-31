package usermachines

import (
	"context"
	"database/sql"
	"errors"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// ErrSessionOfAnotherMachine means the pb session of a team's token is signed in on another machine.
var ErrSessionOfAnotherMachine = errors.New("this session is signed in on another machine")

// teamTokenTeam is the team whose API token the request runs with, else "". A recipe places its machine itself.
func teamTokenTeam(ctx context.Context) string {
	if _, recipe := auth.RecipeFromContext(ctx); recipe {
		return ""
	}
	pin, _ := workspace.Pinned(ctx)
	return pin.TeamID
}

// refuseTeamTokenAdoptionTx refuses a team's token the setup of a machine outside the team, except the one its session
// is signed in on, which may still wait for the team's approval.
func refuseTeamTokenAdoptionTx(ctx context.Context, tx *db.Tx, account, machineID, session string) error {
	team := teamTokenTeam(ctx)
	if team == "" {
		return nil
	}
	var own bool
	err := tx.QueryRow(ctx, `SELECT paperboat.workspace_sees_item($1,$2,'machine',$3)
	 OR EXISTS(SELECT 1 FROM cli_client_sessions WHERE id=$4 AND user_id=$1 AND user_machine_id=$3)`, account, team, machineID, session).Scan(&own)
	if err == nil && !own {
		return workspace.ErrForbidden
	}
	return err
}

// placeTeamTokenMachineTx puts a machine that a team's token set up into that team, as pairing for the team does, and
// signs the session in on it, so it can finish the setup while the team's approval is pending.
func placeTeamTokenMachineTx(ctx context.Context, tx *db.Tx, account, machineID, session string) error {
	team := teamTokenTeam(ctx)
	if team == "" {
		return nil
	}
	bound, err := tx.Queries().BindCLIClientSessionToUserMachine(ctx, dbsqlc.BindCLIClientSessionToUserMachineParams{TargetMachineID: sql.NullString{String: machineID, Valid: true}, TargetCLISessionID: session, TargetUserID: account})
	if err != nil {
		return err
	}
	admission, err := teams.ShareEnrolledMachineTx(ctx, tx, account, team, machineID)
	if err == nil && admission == teams.AdmissionPending && bound != 1 {
		return ErrSessionOfAnotherMachine // it could not finish the setup of a machine the team has not approved
	}
	return err
}
