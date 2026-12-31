package signin

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
)

// startedBySQL picks the sessions that a provider ($1: its id and a colon) began: the one it names ($2: $1 and that name), and
// those of the person ($3 at the provider $4) it did not name, or all of theirs when it names no session now.
// shortcut: it reads every open session, an index on method when a server has very many.
const startedBySQL = `($2<>$1 AND method=$2 OR (method=$1 OR $2=$1 AND starts_with(method,$1))
 AND user_id IN (SELECT i.user_id FROM user_identities i WHERE i.provider=$4 AND i.provider_subject=$3))`

// ProviderSignOut ends the browser sessions that provider id began for whom token names. It is a sign-out, not a ban: pb,
// computers, API tokens and sessions begun another way stay.
func (s *Service) ProviderSignOut(ctx context.Context, id, token string) error {
	// Also one that is switched off: its sessions go on.
	p, err := scanProvider(s.Store.Pool().QueryRow(ctx, `SELECT `+providerColumns+` FROM paperboat.sign_in_providers WHERE id=$1`, id))
	if errors.Is(err, ErrNotFound) {
		return oidclogin.ErrLogoutToken
	}
	if err != nil {
		return err
	}
	said, err := s.OIDC.VerifyLogout(ctx, s.client(p, PurposeSignIn), token)
	if err != nil {
		return err
	}
	return s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var ended []string
		for _, query := range []string{
			`UPDATE sessions SET revoked_at=now(),updated_at=now(),version=version+1 WHERE revoked_at IS NULL AND expires_at>now() AND ` + startedBySQL + ` RETURNING user_id`,
			`DELETE FROM pending_sign_ins WHERE ` + startedBySQL + ` RETURNING user_id`,
			`UPDATE operator_sessions s SET revoked_at=now() FROM operator_accounts a WHERE a.id=s.operator_id AND s.revoked_at IS NULL AND s.expires_at>now() AND ` + startedBySQL + ` RETURNING user_id`,
		} {
			rows, err := tx.Query(ctx, query, p.id+":", p.id+":"+said.Session, said.Subject, identity{provider: p.id}.name())
			if err != nil {
				return err
			}
			users, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			ended = append(ended, users...)
		}
		slices.Sort(ended)
		for _, userID := range slices.Compact(ended) {
			if err := audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorSystem, EventType: "user.signed_out_by_provider",
				ResourceType: "user", ResourceID: userID, Metadata: map[string]any{"provider": p.name}}); err != nil {
				return err
			}
		}
		return nil
	})
}
