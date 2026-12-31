// Package teaminbox implements the inbox: a sender asks to send files to a recipient's machine, and
// nothing flows until the recipient decides. Service stores the recipient and sender policies and the
// requests, bounds manifests, and checks the exact machine capability and current team authority under
// a team lock; Consume makes an approval single-use just before the file-transfer credential is
// minted. Delivery receipts go out by mail through a worker.
package teaminbox

import (
	"context"
	"net/mail"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
	"github.com/pinksaucepasta/paperboat/shared/smtpmail"
)

// SMTPReceiptSender sends receipts through Paperboat's mail server. Without one a receipt is transactionalmail.ErrOff.
type SMTPReceiptSender struct {
	Mail *transactionalmail.Service
}

func validMailbox(value string) bool {
	if value == "" || len(value) > 320 || strings.ContainsAny(value, "\r\n\x00") {
		return false
	}
	parsed, err := mail.ParseAddress(value)
	return err == nil && parsed.Address == value
}

// receiptDeliveryError keeps the mail server's name and answer out of the text; the cause stays reachable.
type receiptDeliveryError struct{ cause error }

func (receiptDeliveryError) Error() string   { return "receipt email delivery failed" }
func (e receiptDeliveryError) Unwrap() error { return e.cause }

func (s *SMTPReceiptSender) SendReceipt(ctx context.Context, message ReceiptMessage) (string, error) {
	if !safeID.MatchString(message.IdempotencyKey) || !validMailbox(message.To) {
		return "", ErrInvalid
	}
	id, err := s.Mail.Send(ctx, smtpmail.Message{ID: message.IdempotencyKey, Date: message.Date, To: []string{message.To}, Subject: message.Subject, Text: message.Text})
	if err != nil {
		return "", receiptDeliveryError{cause: err}
	}
	return id, nil
}
