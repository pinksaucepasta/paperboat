package teamidentity

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

func (s *Service) signOutURL(team string) string {
	return strings.TrimRight(s.company.PublicBaseURL, "/") + "/v1/auth/teams/" + url.PathEscape(team) + "/sign-out"
}

// CompanySignOut ends what the session or the person that the token of the team's provider names began, in this team only: the
// browser sessions that the company opened end, and the team's sign-in time is reset, as when it runs out. As on a self-hosted
// server (signin.ProviderSignOut), a named session ends alone, with those whose name the provider did not give at their start.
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
		var account string // of the person, when the token says who
		err := tx.QueryRow(ctx, `SELECT account_id FROM team_company_identities WHERE team_id=$1 AND issuer=$2 AND subject=$3`, team, live.Issuer, said.Subject).Scan(&account)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		accounts := func(query string, args ...any) ([]string, error) {
			rows, err := tx.Query(ctx, query, args...)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, pgx.RowTo[string])
		}
		ended, err := accounts(`UPDATE sessions SET revoked_at=now(),updated_at=now(),version=version+1 WHERE revoked_at IS NULL AND expires_at>now() AND starts_with(method,$1)
 AND ($2<>'' AND split_part(method,':',3)=$2 OR ($2='' OR split_part(method,':',3)='') AND user_id=$3) RETURNING user_id`, auth.CompanyMethod(team), url.QueryEscape(said.Session), account)
		if err != nil {
			return err
		}
		members, err := accounts(`UPDATE team_members SET sso_verified_at=NULL WHERE team_id=$1 AND active AND sso_verified_at IS NOT NULL
 AND ($2<>'' AND sso_session=$2 OR ($2='' OR coalesce(sso_session,'')='') AND account_id=$3) RETURNING account_id`, team, said.Session, account)
		if err != nil {
			return err
		}
		for _, account := range members { // who hears of a sign-in (record_company_signin) hears of its end
			if _, err = tx.Exec(ctx, `SELECT publish_team_hosts_peer_network($1),publish_account_topic(ARRAY[$2::text],'peer_network') WHERE NOT team_member_sso_ok($1,$2)`, team, account); err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, `SELECT publish_account_topic(ARRAY[$1::text],'machine_access')`, account); err != nil {
				return err
			}
		}
		ended = append(ended, members...)
		slices.Sort(ended)
		for _, account := range slices.Compact(ended) {
			if err = teams.AuditDirectoryChangeTx(ctx, tx, "", team, "sso.signed_out", map[string]any{"target_account": account}); err != nil {
				return err
			}
		}
		return nil
	})
}
