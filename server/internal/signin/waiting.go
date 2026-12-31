package signin

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/accountdeletion"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// People who made an account by themselves and wait for an admin (auth.StatusWaiting). auth.CreateAccountTx makes them wait, and
// beginTx, which every sign-in passes, says so instead of making a session.

const (
	waitingDays  = 30 // then they are declined by themselves
	waitingBatch = 50
	eachFor      = 5 * time.Second // of one request of the panel; each person is approved or declined on their own
)

// invitedTx says whether an open invitation, into a team or to the server, is for this address.
func invitedTx(ctx context.Context, tx *db.Tx, email string) (invited bool, err error) {
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_invitations i JOIN teams t USING(team_id) WHERE paperboat.canonical_email_address(i.recipient_email)=paperboat.canonical_email_address($1)
  AND i.accepted_at IS NULL AND i.cancelled_at IS NULL AND i.expires_at>now() AND t.deleted_at IS NULL AND NOT t.suspended)
 OR EXISTS(SELECT 1 FROM sign_in_links WHERE kind='invitation' AND invitation_id IS NULL AND email=$1 AND expires_at>now())`, email).Scan(&invited)
	return invited, err
}

// letInvitedInTx lets in somebody who waits although an invitation is for their confirmed address: they signed up without its link,
// or it came later.
func letInvitedInTx(ctx context.Context, tx *db.Tx, userID string) (bool, error) {
	var email string
	err := tx.QueryRow(ctx, `SELECT lower(primary_email) FROM users WHERE id=$1 AND email_verified`, userID).Scan(&email)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	invited, err := invitedTx(ctx, tx, email)
	if err != nil || !invited {
		return false, err
	}
	return auth.ApproveTx(ctx, tx, userID, true)
}

// Approve lets in somebody who waits. They join the team for new people now, and get a mail where there is a mail server.
func (s *Service) Approve(ctx context.Context, admin, userID string) error {
	return s.Teams.InMembershipTx(ctx, func(ctx context.Context, tx *db.Tx) error { return s.approveTx(ctx, tx, admin, userID) })
}

func (s *Service) approveTx(ctx context.Context, tx *db.Tx, admin, userID string) error {
	if waited, err := auth.ApproveTx(ctx, tx, userID, false); err != nil {
		return err
	} else if !waited {
		return ErrNotWaiting
	}
	email, err := emailTx(ctx, tx, userID)
	if err != nil {
		return err
	}
	if err = s.mailTx(ctx, tx, email, approvedMail(s.ConsoleOrigin)); err != nil && !errors.Is(err, ErrMailOff) {
		return err
	}
	return adminEventTx(ctx, tx, admin, "user.approved", "account", userID)
}

// waitingIDs are the first who wait since before or longer.
func waitingIDs(ctx context.Context, q *db.Pool, before time.Time) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT id FROM paperboat.users WHERE status='waiting' AND created_at<=$1 ORDER BY created_at,id LIMIT $2`, before, waitingBatch)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Decline deletes the account of somebody who waits, so that their address is free again.
func (s *Service) Decline(ctx context.Context, admin, userID string) error {
	return s.decline(ctx, userID, func(ctx context.Context, tx *db.Tx) error {
		return adminEventTx(ctx, tx, admin, "user.declined", "account", userID)
	})
}

// Left says how many of those who waited Before still do.
type Left struct {
	Waiting int       `json:"waiting"`
	Before  time.Time `json:"before"`
}

// ApproveWaiting lets in the first of everybody who waited before (eachWaiting).
func (s *Service) ApproveWaiting(ctx context.Context, admin string, before *time.Time) (Left, error) {
	return s.eachWaiting(ctx, admin, before, s.Approve)
}

// DeclineWaiting declines the first of everybody who waited before (eachWaiting).
func (s *Service) DeclineWaiting(ctx context.Context, admin string, before *time.Time) (Left, error) {
	return s.eachWaiting(ctx, admin, before, s.Decline)
}

// eachWaiting does act for the first of everybody who waited before, or now when it is nil. The panel asks again with the answer's
// Before until nobody is left, so whoever signs up meanwhile goes on waiting.
func (s *Service) eachWaiting(ctx context.Context, admin string, before *time.Time, act func(ctx context.Context, admin, userID string) error) (Left, error) {
	var out Left
	// The database's clock, which stamps the accounts.
	if err := s.Store.Pool().QueryRow(ctx, `SELECT now()`).Scan(&out.Before); err != nil {
		return Left{}, err
	}
	if before != nil {
		if before.After(out.Before) {
			return Left{}, ErrInvalid
		}
		out.Before = *before
	}
	ids, err := waitingIDs(ctx, s.Store.Pool(), out.Before)
	if err != nil {
		return Left{}, err
	}
	for start := time.Now(); len(ids) > 0 && time.Since(start) < eachFor; ids = ids[1:] {
		if err = act(ctx, admin, ids[0]); err != nil && !errors.Is(err, ErrNotWaiting) {
			return Left{}, err
		}
	}
	err = s.Store.Pool().QueryRow(ctx, `SELECT count(*) FROM paperboat.users WHERE status='waiting' AND created_at<=$1`, out.Before).Scan(&out.Waiting)
	return out, err
}

func (s *Service) decline(ctx context.Context, userID string, record func(context.Context, *db.Tx) error) error {
	err := s.Accounts.EraseWaiting(ctx, userID, record)
	if errors.Is(err, accountdeletion.ErrAccountNotActive) {
		return ErrNotWaiting
	}
	return err
}

// DeclineOld declines whoever has waited for waitingDays.
func (s *Service) DeclineOld(ctx context.Context) error {
	ids, err := waitingIDs(ctx, s.Store.Pool(), time.Now().AddDate(0, 0, -waitingDays))
	if err != nil {
		return err
	}
	var failures error
	for _, id := range ids {
		err := s.decline(ctx, id, func(ctx context.Context, tx *db.Tx) error {
			return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorType: audit.ActorSystem, EventType: "user.declined", ResourceType: "account", ResourceID: id,
				Metadata: map[string]any{"after_days": waitingDays}})
		})
		if err != nil && !errors.Is(err, ErrNotWaiting) {
			failures = errors.Join(failures, err)
		}
	}
	return failures
}
