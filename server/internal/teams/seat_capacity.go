package teams

import (
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
)

var ErrSeatRequired = errors.New("buy a seat before inviting another member")

// SeatUsageTx shares the team mutation lock with invites, acceptance and billing.
// An accepted invitation exchanges its reservation for membership in one transaction.
func SeatUsageTx(ctx context.Context, tx *db.Tx, team string) (int, error) {
	var used int
	err := tx.QueryRow(ctx, `SELECT
 (SELECT count(*) FROM team_members WHERE team_id=$1 AND active) +
 (SELECT count(*) FROM team_invitations WHERE team_id=$1 AND accepted_at IS NULL
 AND cancelled_at IS NULL AND expires_at>now())`, team).Scan(&used)
	return used, err
}

func reserveInvitationSeatTx(ctx context.Context, tx *db.Tx, team string) error {
	return seatsTx(ctx, tx, team, 1)
}

// SeatsCoverTx refuses with ErrSeatRequired when the team has more members and open invitations than seats: somebody else took
// the one that was bought for whom the caller just let in.
func SeatsCoverTx(ctx context.Context, tx *db.Tx, team string) error {
	return seatsTx(ctx, tx, team, 0)
}

// seatsTx refuses with ErrSeatRequired when the seats do not cover everybody and more people.
func seatsTx(ctx context.Context, tx *db.Tx, team string, more int) error {
	used, err := SeatUsageTx(ctx, tx, team)
	if err != nil {
		return err
	}
	var capacity int
	err = tx.QueryRow(ctx, `SELECT coalesce((SELECT least(quantity,coalesce(scheduled_quantity,quantity),coalesce(pending_seat_capacity,quantity))
 FROM billing_workspaces WHERE team_id=$1 AND team_paid_entitled($1)),0)`, team).Scan(&capacity)
	if err != nil {
		return err
	}
	// An operator's seat override replaces what the team bought (a paid team's too).
	override, overridden, err := planlimits.SeatsOverrideTx(ctx, tx, team)
	if err != nil {
		return err
	}
	if overridden {
		capacity = override
	} else if planlimits.NoPlans() {
		return nil // no seats are sold; the member ceiling applies
	}
	if used+more > capacity {
		return ErrSeatRequired
	}
	return nil
}
