package auth

import (
	"context"
	"errors"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// A company's sign-in opens the team, and an account only when it made that account itself (users.made_by_company: the team
// with its own provider, or the SAML connection). Whoever controls the company's provider can make it say any address, so an
// account that exists is never opened by one: its person signs in to it on the usual page and only connects the company. The
// same page makes a company's account the person's own, because it proves the mailbox; from then on the company does not
// open it either.

// ErrCompanyAccountFirst says that the company vouched for a person whose account it did not make.
var ErrCompanyAccountFirst = errors.New("this address has an account; sign in to it first, then to the company")

const methodSSO = "SSO"

// companyConnectionTx is the active SAML connection of the team behind the hosted sign-in's organization, or empty.
func companyConnectionTx(ctx context.Context, tx *db.Tx, organization string) (id string, err error) {
	err = tx.QueryRow(ctx, `SELECT coalesce((SELECT c->>'id' FROM teams t JOIN team_identity_state s ON s.team_id=t.team_id, jsonb_array_elements(s.connections) c
 WHERE t.workos_organization_id=$1 AND t.deleted_at IS NULL AND c->>'state'='active' LIMIT 1),'')`, organization).Scan(&id)
	return id, err
}

// companyOpensTx refuses an account the connection did not make, unless its person has it open in this browser.
func companyOpensTx(ctx context.Context, tx *db.Tx, account, open, connection string) error {
	if account == open {
		return nil
	}
	var made bool
	if err := tx.QueryRow(ctx, `SELECT $2<>'' AND made_by_company IS NOT DISTINCT FROM $2 FROM users WHERE id=$1`, account, connection).Scan(&made); err != nil {
		return err
	}
	if !made {
		return ErrCompanyAccountFirst
	}
	return nil
}

// claimAccountTx makes a company's account the person's own after they proved the mailbox. Until then others may have used it:
// what still lets them in ends: browsers, pb and phone logins (whose SSH, E2EE and network keys end by trigger, and with them
// a phone's notices), personal tokens and access keys, recipes, agents, open invitations and shared recordings. Nothing the
// account holds is deleted, and machines stay connected: they have credentials of their own. A team's API tokens stay too:
// they reach only that team.
func claimAccountTx(ctx context.Context, tx *db.Tx, account string) error {
	tag, err := tx.Exec(ctx, `UPDATE users SET made_by_company=NULL WHERE id=$1 AND made_by_company IS NOT NULL`, account)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	const logins = `SELECT c.id FROM cli_client_sessions c LEFT JOIN api_tokens t ON t.id=c.api_token_id WHERE c.user_id=$1 AND t.team_id IS NULL`
	for _, end := range []string{
		`UPDATE sessions SET revoked_at=now(),updated_at=now(),version=version+1 WHERE user_id=$1 AND revoked_at IS NULL`,
		`UPDATE browser_access_sessions SET revoked_at=now() WHERE (account_id=$1 OR owner_account_id=$1) AND revoked_at IS NULL`,
		`UPDATE cli_access_tokens SET revoked_at=coalesce(revoked_at,now()) WHERE cli_client_session_id IN (` + logins + `)`,
		`UPDATE cli_refresh_tokens SET state='revoked',revoked_at=coalesce(revoked_at,now()) WHERE state<>'revoked' AND cli_client_session_id IN (` + logins + `)`,
		`UPDATE user_machine_access_sessions SET state='revoked',revoked_at=now(),revocation_reason='account_claimed',updated_at=now() WHERE user_id=$1 AND state='active' AND cli_client_session_id IN (` + logins + `)`,
		`UPDATE cli_client_sessions SET state='revoked',revoked_at=now(),revocation_reason='account_claimed',version=version+1 WHERE state='active' AND id IN (` + logins + `)`,
		`UPDATE api_tokens SET revoked_at=now(),revoked_by=$1 WHERE account_id=$1 AND team_id IS NULL AND revoked_at IS NULL`,
		`UPDATE recipes SET revoked_at=now(),revoked_by=$1 WHERE account_id=$1 AND revoked_at IS NULL`,
		`UPDATE device_grants SET state='denied',denied_at=now(),version=version+1 WHERE user_id=$1 AND state IN('pending','approved')`,
		`DELETE FROM access_keys k USING tunnels t WHERE k.created_by=$1 AND k.resource_kind='tunnel' AND t.id=k.resource_id AND t.owner_team_id IS NULL`,
		`UPDATE team_invitations SET cancelled_at=now() WHERE created_by=$1 AND directory_user_id IS NULL AND accepted_at IS NULL AND cancelled_at IS NULL`,
		`DELETE FROM recording_shares WHERE created_by=$1`,
		`UPDATE mcp_authorizations SET revoked_at=now() WHERE user_id=$1 AND revoked_at IS NULL`,
	} {
		if _, err = tx.Exec(ctx, end, account); err != nil {
			return err
		}
	}
	return nil
}
