// Package transactionalmail sends durable product mail without owning product state.
package transactionalmail

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/workers"
	"github.com/pinksaucepasta/paperboat/shared/smtpmail"
)

const (
	maxAttempts  = 12 // with maxDelay about 20 hours, inside the horizon
	maxDelay     = 4 * time.Hour
	retryHorizon = 23 * time.Hour
	payloadLimit = 64 << 10
)

type Message struct {
	To      []string `json:"to"`
	Subject string   `json:"subject"`
	HTML    string   `json:"html"`
	Text    string   `json:"text"`
}

type Service struct {
	DB *db.DB
	// Policy is what every mail looks like and links to.
	Policy config.TransactionalMail
	// Deliver hands a mail to the mail server; nil is smtpmail.Server.Send.
	Deliver func(context.Context, smtpmail.Server, smtpmail.Message) (messageID string, err error)
}

// EnqueueTx stores the finished mail under a stable id (its idempotency key)
// atomically with the caller's product change. A nil invitation is generic mail. Without a mail server it is ErrOff.
func EnqueueTx(ctx context.Context, tx *db.Tx, id string, invitation *string, message Message) error {
	payload, err := json.Marshal(message)
	if err != nil {
		return err
	}
	if len(payload) > payloadLimit || len(id) < 1 || len(id) > 256 {
		return errors.New("mail request exceeds payload or idempotency key bounds")
	}
	if on, err := OnTx(ctx, tx); err != nil {
		return err
	} else if !on {
		return ErrOff
	}
	_, err = tx.Exec(ctx, `INSERT INTO transactional_mail_outbox(mail_id,invitation_id,payload) VALUES($1,$2,$3)`, id, invitation, payload)
	return err
}

// EnqueueOnceTx is EnqueueTx for notices that must be sent at most once per stable id: a repeated call with the same id
// is a no-op, and so is every call while there is no mail server. It reports whether it queued the mail.
func EnqueueOnceTx(ctx context.Context, tx *db.Tx, id string, message Message) (bool, error) {
	payload, err := json.Marshal(message)
	if err != nil {
		return false, err
	}
	if len(payload) > payloadLimit || len(id) < 1 || len(id) > 256 {
		return false, errors.New("mail request exceeds payload or idempotency key bounds")
	}
	if on, err := OnTx(ctx, tx); err != nil || !on {
		return false, err
	}
	result, err := tx.Exec(ctx, `INSERT INTO transactional_mail_outbox(mail_id,payload) VALUES($1,$2) ON CONFLICT(mail_id) DO NOTHING`, id, payload)
	if err != nil {
		return false, err
	}
	return result.RowsAffected() == 1, nil
}

// Dispatch sends at most one item. Claim leases survive process crashes. The mail server
// is never called in a database transaction; a retry sends the same bytes.
func (s *Service) Dispatch(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second) // under the lease, over one send
	defer cancel()
	server, err := ReadServer(ctx, s.DB)
	if err != nil || server == nil {
		return err // without a mail server nothing goes out
	}
	var id string
	var payload []byte
	var attempts int
	var queuedAt time.Time
	// Suppress obsolete invitation messages, including earlier resend generations.
	_, err = s.DB.SQL().ExecContext(ctx, `UPDATE transactional_mail_outbox o SET state='cancelled',payload='{}' WHERE state='queued' AND invitation_id IS NOT NULL AND EXISTS(SELECT 1 FROM team_invitations i JOIN teams t USING(team_id) WHERE i.invitation_id=o.invitation_id AND (i.accepted_at IS NOT NULL OR i.cancelled_at IS NOT NULL OR i.expires_at<=now() OR t.deleted_at IS NOT NULL OR t.suspended OR i.latest_mail_id IS DISTINCT FROM o.mail_id))`)
	if err != nil {
		return err
	}
	// Mail services that drop repeats remember an id for a day. Never retry a send that may have worked beyond 23h.
	_, err = s.DB.SQL().ExecContext(ctx, `UPDATE transactional_mail_outbox SET state='failed' WHERE state='queued' AND (attempts>=$1 OR first_attempt_at<now()-$2*interval '1 second') AND (lease_until IS NULL OR lease_until<now())`, maxAttempts, int64(retryHorizon/time.Second))
	if err != nil {
		return err
	}
	err = s.DB.SQL().QueryRowContext(ctx, `UPDATE transactional_mail_outbox SET lease_until=now()+interval '1 minute',first_attempt_at=coalesce(first_attempt_at,now()),attempts=attempts+1 WHERE mail_id=(SELECT mail_id FROM transactional_mail_outbox WHERE state='queued' AND next_attempt_at<=now() AND (lease_until IS NULL OR lease_until<now()) ORDER BY next_attempt_at,mail_id FOR UPDATE SKIP LOCKED LIMIT 1) RETURNING mail_id,payload,attempts,created_at`).Scan(&id, &payload, &attempts, &queuedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var message Message
	if err = json.Unmarshal(payload, &message); err != nil {
		return err
	}
	messageID, sendErr := s.send(ctx, *server, smtpmail.Message{ID: id, Date: queuedAt, To: message.To, Subject: message.Subject, Text: message.Text, HTML: message.HTML})
	// The answer is noted even when the server is told to stop meanwhile: a mail noted as unsent goes out twice.
	ctx, cancelNote := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelNote()
	switch {
	case sendErr == nil:
		_, err = s.DB.SQL().ExecContext(ctx, `UPDATE transactional_mail_outbox SET state='sent',accepted_at=now(),provider_id=$2,lease_until=NULL,payload='{}' WHERE mail_id=$1`, id, messageID)
	case smtpmail.Untold(sendErr):
		// Every mail would fail like this one, so the queue waits for the mail server and no mail loses a try. The
		// error makes it one problem of this worker, not one per mail.
		_, err = s.DB.SQL().ExecContext(ctx, `UPDATE transactional_mail_outbox SET lease_until=NULL,attempts=attempts-1,first_attempt_at=CASE WHEN attempts>1 THEN first_attempt_at END WHERE mail_id=$1 AND state='queued'`, id)
		return errors.Join(sendErr, err)
	default:
		state := "failed"
		if !smtpmail.Refused(sendErr) && attempts < maxAttempts {
			state = "queued"
		}
		delay := min(time.Duration(1<<uint(attempts))*time.Minute, maxDelay)
		slog.WarnContext(ctx, "mail not sent", "mail_id", id, "attempt", attempts, "state", state, "error", sendErr)
		_, err = s.DB.SQL().ExecContext(ctx, `UPDATE transactional_mail_outbox SET state=$2,lease_until=NULL,next_attempt_at=now()+$3*interval '1 second' WHERE mail_id=$1 AND state='queued'`, id, state, int64(delay/time.Second))
		if !smtpmail.Refused(sendErr) { // an address that does not exist is nobody's problem here
			workers.IterationFailure(ctx, "worker_iteration", "worker_iteration_failed", sendErr)
		}
	}
	return err
}

// Run keeps transient database failures recoverable and reports only safe worker
// metadata. Each iteration has its own deadline; shutdown interrupts the wait.
func (s *Service) Run(ctx context.Context) error {
	for {
		finish := workers.BeginIteration(ctx, time.Second)
		err := s.Dispatch(ctx)
		finish(err)
		delay := time.Second
		if err != nil {
			delay = 30 * time.Second
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
