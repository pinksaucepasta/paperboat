package teamidentity

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

func (s *Service) signOutURL(team string) string {
	return strings.TrimRight(s.company.PublicBaseURL, "/") + "/v1/auth/teams/" + url.PathEscape(team) + "/sign-out"
}

// CompanySignOut ends the company sign-in of whom the token of the team's provider names, in this team only, as when its time
// runs out: the team asks for it again.
// shortcut: a token that names only a session (sid) ends nothing, a column on team_company_identities when a provider needs it.
func (s *Service) CompanySignOut(ctx context.Context, team, token string) error {
	if s.company == nil {
		return oidclogin.ErrLogoutToken
	}
	live, err := provider(ctx, s.db.Pool(), team, true)
	if err != nil {
		return err
	}
	if live == nil {
		return oidclogin.ErrLogoutToken
	}
	said, err := s.company.OIDC.VerifyLogout(ctx, live.registration(""), token)
	if err != nil {
		return err
	}
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var account string
		err := tx.QueryRow(ctx, `UPDATE team_members m SET sso_verified_at=NULL FROM team_company_identities i
 WHERE m.team_id=$1 AND m.active AND m.sso_verified_at IS NOT NULL AND i.team_id=m.team_id AND i.account_id=m.account_id AND i.issuer=$2 AND i.subject=$3
 RETURNING m.account_id`, team, live.Issuer, said.Subject).Scan(&account)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		// Who hears of a sign-in (record_company_signin) hears of its end.
		if _, err = tx.Exec(ctx, `SELECT publish_team_hosts_peer_network($1),publish_account_topic(ARRAY[$2::text],'peer_network') WHERE NOT team_member_sso_ok($1,$2)`, team, account); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `SELECT publish_account_topic(ARRAY[$1::text],'machine_access')`, account); err != nil {
			return err
		}
		return teams.AuditDirectoryChangeTx(ctx, tx, "", team, "sso.signed_out", map[string]any{"target_account": account})
	})
}
