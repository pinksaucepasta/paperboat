package operator

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
	"github.com/pinksaucepasta/paperboat/shared/paging"
)

// MailFailure is a transactional mail that stayed undelivered past its retries (8 attempts or 23 h). The message body
// and recipient are never shown.
type MailFailure struct {
	ID             string     `json:"id"`
	InvitationID   string     `json:"invitation_id,omitempty"`
	Attempts       int32      `json:"attempts"`
	FirstAttemptAt *time.Time `json:"first_attempt_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
}

type MailFailurePage = paging.Page[MailFailure]

func readMailFailures(ctx context.Context, tx *db.Tx, target, after string, limit int) (p MailFailurePage, err error) {
	if target != "" {
		return p, ErrInvalid
	}
	p, err = newest(ctx, tx, rowSet{from: ` transactional_mail_outbox o WHERE o.state='failed'`}, paging.List{Name: "admin-mail-failures"}, "o.created_at", "o.mail_id",
		`coalesce(o.invitation_id,''),o.attempts,o.first_attempt_at,o.created_at FROM p JOIN transactional_mail_outbox o ON o.mail_id=p.id`, after, limit,
		func(v *MailFailure) []any {
			return []any{&v.ID, &v.InvitationID, &v.Attempts, &v.FirstAttemptAt, &v.CreatedAt}
		})
	return p, err
}

// RedriveMail puts a failed mail back in the queue with fresh attempts. The attempt clock restarts too: the 23 h
// horizon counts from first_attempt_at, so keeping it would fail the mail again at the next dispatch.
// transactionalmail.ErrOff: it would wait for a mail server set much later.
// ErrNotFound: no such mail, or it is not failed (sent mail must never be sent twice).
func (s *Service) RedriveMail(ctx context.Context, actor, mailID string) error {
	return s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if on, err := transactionalmail.OnTx(ctx, tx); err != nil {
			return err
		} else if !on {
			return transactionalmail.ErrOff
		}
		tag, err := tx.Exec(ctx, `UPDATE paperboat.transactional_mail_outbox SET state='queued',attempts=0,first_attempt_at=NULL,lease_until=NULL,next_attempt_at=now() WHERE mail_id=$1 AND state='failed'`, mailID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrNotFound
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: audit.ActorAdmin, EventType: "mail.retried", ResourceType: "mail", ResourceID: mailID})
	})
}
