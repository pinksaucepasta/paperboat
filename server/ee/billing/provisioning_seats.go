package billing

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// seatRetryWait is how long EnsureSeats leaves a card alone that was declined. An owner who buys a seat by hand ends the wait.
const seatRetryWait = time.Hour

// EnsureSeats buys seats, as owner, until the team has at least quantity (directory sync and JIT provisioning, PLAN F19-05:
// "seats are added automatically, charged as a normal seat change"). It does nothing when the team already has enough. A purchase
// that was begun is finished first, with its own key, and only then is it seen whether one is still missing: so repeated and
// parallel calls pay once for a seat. What ended, well or not, is never replayed.
func (s *WorkspaceService) EnsureSeats(ctx context.Context, owner, team string, quantity int) error {
	for range 3 {
		var seats int
		var open string
		var declined bool
		if err := s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			w, err := WorkspaceTx(ctx, tx, owner, team, true)
			if err != nil {
				return err
			}
			if seats = w.Quantity; w.ScheduledQuantity != nil {
				seats = min(seats, *w.ScheduledQuantity) // a reduction that waits for the renewal
			}
			open, declined = "", false
			var key, state string
			var recent bool
			err = tx.QueryRow(ctx, `SELECT idempotency_key,state,updated_at>now()-make_interval(secs=>$2) FROM billing_workspace_operations WHERE workspace_id=$1 AND kind='seats'
			 ORDER BY state IN ('pending','uncertain') DESC,updated_at DESC LIMIT 1`, w.ID, seatRetryWait.Seconds()).Scan(&key, &state, &recent)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if state == "pending" || state == "uncertain" {
				open = key
			}
			declined = state == "failed" && recent
			return err
		}); err != nil {
			return err
		}
		if open != "" {
			if _, err := s.applySeatOperation(ctx, open); err != nil {
				return err
			}
			continue
		}
		if seats >= quantity {
			return nil
		}
		if declined {
			return ErrWorkspaceOperationFailed
		}
		if _, err := s.ChangeSeats(ctx, owner, team, quantity, "ensure-seats:"+uuid.NewString(), nil); !errors.Is(err, ErrCheckoutPending) {
			return err
		}
	}
	return ErrCheckoutPending
}
