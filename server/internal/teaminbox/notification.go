package teaminbox

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
	"github.com/pinksaucepasta/paperboat/server/internal/workers"
	"github.com/pinksaucepasta/paperboat/shared/smtpmail"
)

type ReceiptMessage struct {
	IdempotencyKey string
	To             string
	Subject        string
	Text           string
	// Date is when the receipt was queued: the same on every try, so a retried mail is the same mail.
	Date time.Time
}

type ReceiptSender interface {
	// A nonempty ID means the mail server took the receipt.
	SendReceipt(context.Context, ReceiptMessage) (providerMessageID string, err error)
}

type ReceiptWorker struct {
	service  *Service
	sender   ReceiptSender
	interval time.Duration
}

func NewReceiptWorker(service *Service, sender ReceiptSender, interval time.Duration) (*ReceiptWorker, error) {
	if service == nil || sender == nil {
		return nil, ErrInvalid
	}
	if interval <= 0 {
		interval = time.Second
	}
	return &ReceiptWorker{service: service, sender: sender, interval: interval}, nil
}

func (w *ReceiptWorker) Run(ctx context.Context) error {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		finishProgress := workers.BeginIteration(ctx, w.interval)
		cycleErr := func() error {
			if err := w.DeliverOne(ctx); err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}

			return nil
		}()
		// A failed delivery is recorded and retried on the next tick; only cancellation ends the worker,
		// so one database error cannot stop the server (S1).
		finishProgress(cycleErr)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// The waits before a receipt's second to fifth try: a mail server that says "later" or is away for some hours loses none.
var receiptDelays = [...]time.Duration{5 * time.Minute, 30 * time.Minute, 3 * time.Hour, 12 * time.Hour}

func (w *ReceiptWorker) DeliverOne(ctx context.Context) error {
	now := w.service.now().UTC()
	var requestID, recipient, email string
	var fileCount, attempts int
	var queuedAt time.Time
	err := w.service.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		return tx.QueryRow(ctx, `WITH candidate AS (SELECT o.request_id FROM team_inbox_receipt_outbox o WHERE o.attempts<5 AND o.next_attempt_at<=$1 AND (o.status IN ('pending','failed') OR o.status='delivering' AND o.updated_at<$1-interval '5 minutes') ORDER BY o.next_attempt_at,o.request_id FOR UPDATE SKIP LOCKED LIMIT 1), claimed AS (UPDATE team_inbox_receipt_outbox o SET status='delivering',attempts=attempts+1,updated_at=$1 FROM candidate WHERE o.request_id=candidate.request_id RETURNING o.request_id,o.recipient_account,o.attempts,o.created_at) SELECT claimed.request_id,claimed.recipient_account,claimed.attempts,claimed.created_at,u.primary_email,coalesce(r.file_count,0) FROM claimed JOIN users u ON u.id=claimed.recipient_account JOIN team_inbox_requests r ON r.request_id=claimed.request_id`, now).Scan(&requestID, &recipient, &attempts, &queuedAt, &email, &fileCount)
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	_ = recipient
	noun, it := "file", "it"
	if fileCount != 1 {
		noun, it = "files", "them"
	}
	message := ReceiptMessage{IdempotencyKey: requestID, Date: queuedAt, To: email, Subject: "Files received in your Paperboat Inbox", Text: fmt.Sprintf("You received %d %s from a teammate. Open your Paperboat Inbox to view %s.", fileCount, noun, it)}
	providerID, sendErr := w.sender.SendReceipt(ctx, message)
	mailOff := errors.Is(sendErr, transactionalmail.ErrOff) // a normal state, not a failure: the files are in the inbox
	if mailOff {
		sendErr = nil
	}
	// The answer is noted even when the server is told to stop meanwhile: a receipt noted as unsent goes out twice.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if providerID != "" {
		_, persistErr := w.service.db.SQL().ExecContext(ctx, `UPDATE paperboat.team_inbox_receipt_outbox SET status='delivered',provider_message_id=$2,last_error_code=NULL,updated_at=$3 WHERE request_id=$1 AND status='delivering'`, requestID, providerID, w.service.now().UTC())
		return persistErr
	}
	if sendErr == nil && !mailOff {
		sendErr = errors.New("email provider returned no message ID")
	}
	status := "failed"
	if mailOff || smtpmail.Refused(sendErr) {
		attempts = 5 // the later tries are not made
	}
	next := now.Add(100 * 365 * 24 * time.Hour)
	if attempts <= len(receiptDelays) {
		next = now.Add(receiptDelays[attempts-1])
	}
	_, err = w.service.db.SQL().ExecContext(ctx, `UPDATE paperboat.team_inbox_receipt_outbox SET status=$2,last_error_code='delivery_failed',next_attempt_at=$3,updated_at=$4,attempts=$5 WHERE request_id=$1 AND status='delivering'`, requestID, status, next, w.service.now().UTC(), attempts)
	if err != nil {
		return errors.Join(sendErr, err)
	}
	workers.IterationFailure(ctx, "worker_iteration", "worker_iteration_failed", sendErr)
	return nil
}
