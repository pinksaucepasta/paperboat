package apitokens

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// refusalLineEvery is how often a refused token gets a line of its own for one reason.
const refusalLineEvery = time.Hour

// Refused records that a known token was used where it may not be: a line at the first refusal for a reason, then at
// most one an hour, which says how many refusals it stands for. Never one for each request.
func (s *Service) Refused(ctx context.Context, p Principal, reason string) error {
	now := s.now().UTC()
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		first, err := tx.Exec(ctx, `INSERT INTO api_token_refusals(token_id,reason,said_at) VALUES($1,$2,$3) ON CONFLICT (token_id,reason) DO NOTHING`, p.TokenID, reason, now)
		if err != nil {
			return err
		}
		times := int64(1)
		if first.RowsAffected() == 0 {
			var said time.Time
			var waiting int64
			err := tx.QueryRow(ctx, `SELECT said_at,waiting FROM api_token_refusals WHERE token_id=$1 AND reason=$2 FOR UPDATE`, p.TokenID, reason).Scan(&said, &waiting)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil // the token went meanwhile
			}
			if err != nil {
				return err
			}
			if now.Sub(said) < refusalLineEvery {
				_, err = tx.Exec(ctx, `UPDATE api_token_refusals SET waiting=waiting+1 WHERE token_id=$1 AND reason=$2`, p.TokenID, reason)
				return err
			}
			times += waiting
			if _, err := tx.Exec(ctx, `UPDATE api_token_refusals SET said_at=$3,waiting=0 WHERE token_id=$1 AND reason=$2`, p.TokenID, reason, now); err != nil {
				return err
			}
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: p.User.ID, ActorType: audit.ActorUser, ActorTokenID: p.TokenID, EventType: "api_token.refused",
			ResourceType: "api_token", ResourceID: p.TokenID, Result: audit.ResultDenied, Reason: reason, Metadata: map[string]any{"count": times}})
	})
}
