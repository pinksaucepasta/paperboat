package teams

import (
	"context"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// departingAccess selects the access sessions that a departure can end: the account's own, the team's on the account's
// personal machines, and those of whoever watches a terminal the account has in the team.
const departingAccess = `SELECT a.id,a.user_id,a.cli_client_session_id,a.user_machine_id FROM user_machine_access_sessions a WHERE a.state='active' AND (a.user_id=$2
 OR a.team_id=$1 AND a.user_machine_id=ANY(ARRAY(SELECT m.id FROM user_machines m WHERE m.user_id=$2 AND m.owner_team_id IS NULL))
 OR a.terminal_session_id=ANY(ARRAY(SELECT t.id FROM user_machine_terminal_sessions t WHERE t.owner_account=$2 AND t.owner_team_id=$1)))`

// fenceDepartingRelayTx makes the relays drop every grant the account's endpoints hold, whether or not one had an open
// access session: such a grant pairs with the team's machines until it expires. An endpoint gets its next grant with its
// next configuration, which no longer has the team. The team's machines keep theirs, also those the account enrolled.
// A team that ends as a whole needs no fence: its members' logins name it (peer_network_identities.relay_teams).
//
// It runs before the departure's own writes and locks what their triggers reach in the order of every other writer: API
// tokens and recipes, CLI sessions, access sessions, then the identities by key (db.RevokeMachinesPeerCredentialsTx).
// Someone who is not a member any more is not fenced again.
func fenceDepartingRelayTx(ctx context.Context, tx *db.Tx, team, account string) error {
	for _, q := range []string{
		`SELECT 1 FROM api_tokens WHERE team_id=$1 AND account_id=$2 AND revoked_at IS NULL ORDER BY id FOR NO KEY UPDATE`,
		`SELECT 1 FROM recipes WHERE team_id=$1 AND account_id=$2 AND revoked_at IS NULL ORDER BY id FOR NO KEY UPDATE`,
		`SELECT 1 FROM cli_client_sessions s WHERE s.user_id=$2 AND s.state='active' AND (s.api_token_id IN (SELECT t.id FROM api_tokens t WHERE t.team_id=$1 AND t.account_id=$2)
 OR s.recipe_id IN (SELECT r.id FROM recipes r WHERE r.team_id=$1 AND r.account_id=$2)) ORDER BY s.id FOR NO KEY UPDATE`,
		departingAccess + ` ORDER BY a.id FOR NO KEY UPDATE`,
		`WITH access AS MATERIALIZED (` + departingAccess + `)
SELECT 1 FROM peer_network_identities n JOIN (
 SELECT user_id,endpoint_id FROM peer_network_identities WHERE user_id=$2 UNION SELECT user_id,cli_client_session_id FROM access
 UNION SELECT m.user_id,m.id FROM access a JOIN user_machines m ON m.id=a.user_machine_id) t ON n.user_id=t.user_id AND n.endpoint_id=t.endpoint_id
ORDER BY n.user_id,n.endpoint_id FOR NO KEY UPDATE OF n`,
		`UPDATE peer_network_identities n SET relay_revocation_generation=greatest(n.config_generation,n.relay_revocation_generation)+1,
 config_generation=greatest(n.config_generation,n.relay_revocation_generation)+1,relay_teams='{}',updated_at=now()
WHERE n.user_id=$2 AND EXISTS(SELECT 1 FROM team_members m WHERE m.team_id=$1 AND m.account_id=$2 AND m.active)
 AND NOT EXISTS(SELECT 1 FROM user_machines m WHERE m.id=n.machine_id AND m.owner_team_id IS NOT NULL)`,
	} {
		if _, err := tx.Exec(ctx, q, team, account); err != nil {
			return err
		}
	}
	return nil
}
