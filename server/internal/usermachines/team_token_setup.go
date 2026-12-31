package usermachines

import (
	"context"
	"database/sql"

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

func pairingOrigin(pairing dbsqlc.UserMachinePairing) auth.Origin {
	return auth.StoredOrigin(pairing.Origin, pairing.ApiTokenID, pairing.RecipeID)
}

// pairingTokenTeamTx is the team whose API token made the install command, else "". A command ends with its token.
func pairingTokenTeamTx(ctx context.Context, tx *db.Tx, pairing dbsqlc.UserMachinePairing) (team string, err error) {
	if !pairing.ApiTokenID.Valid {
		return "", nil
	}
	err = tx.QueryRow(ctx, `SELECT coalesce(team_id,'') FROM api_tokens WHERE id=$1 AND revoked_at IS NULL AND expires_at>now()`, pairing.ApiTokenID.String).Scan(&team)
	if exactNoRows(err) {
		return "", ErrEnrollmentTokenExpired
	}
	return team, err
}

// withPairingToken is ctx as a request of the API token that made the pairing: a computer that pairs or fetches its
// installation shows no credential, and what a team lets that token do does not wait for its person's company sign-in.
func withPairingToken(ctx context.Context, account, apiToken sql.NullString) context.Context {
	if !apiToken.Valid {
		return ctx
	}
	return db.WithCredential(ctx, account.String, apiToken.String)
}

// refuseEndedOriginTx refuses the installation of verifier when its origin is unknown or has ended since, or the person
// whose API token it is may no longer install on the machine.
func refuseEndedOriginTx(ctx context.Context, tx *db.Tx, verifierHash []byte) error {
	var ended bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM user_machine_pairings p LEFT JOIN api_tokens t ON t.id=p.api_token_id LEFT JOIN recipes r ON r.id=p.recipe_id
 WHERE p.verifier_hash=$1 AND (p.origin IS NULL AND p.state IN ('approved','consumed') OR r.revoked_at IS NOT NULL OR t.revoked_at IS NOT NULL OR t.expires_at<=now()
  OR t.id IS NOT NULL AND p.user_machine_id IS NOT NULL AND NOT machine_management_allowed(t.account_id,p.user_machine_id)))`, verifierHash).Scan(&ended)
	if err == nil && ended {
		return ErrInstallationExpired
	}
	return err
}

// refuseOutsideTokenTeamTx refuses team's token ("" is none) the setup of a machine that is not the team's own: one that
// is only shared with it stays its person's.
func refuseOutsideTokenTeamTx(ctx context.Context, tx *db.Tx, team, machineID string) error {
	if team == "" {
		return nil
	}
	var here bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM user_machines WHERE id=$1 AND owner_team_id=$2)`, machineID, team).Scan(&here)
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
