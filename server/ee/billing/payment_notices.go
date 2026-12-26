package billing

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/announcements"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
)

type renewalCopy struct {
	title, body, subject, heading string
}

// fitNoticeName clips name on a rune boundary so the surrounding sentence (date, instructions) stays whole within MaxBody.
func fitNoticeName(name string, build func(string) string) string {
	return build(announcements.Clip(name, announcements.MaxBody-utf8.RuneCountInString(build(""))))
}

func failedRenewalCopy(name string, team, canManage bool, deadline time.Time) renewalCopy {
	if !team {
		return renewalCopy{
			title: "Pro payment failed", subject: "Paperboat: Pro payment failed", heading: "Payment failed",
			body: fmt.Sprintf("Payment failed. Pro stays until %s, then this workspace is on Free until it is paid.", transactionalmail.Day(deadline.UTC())),
		}
	}
	suffix := ""
	if !canManage {
		suffix = " Ask the owner or a billing admin to pay in Billing."
	}
	day := transactionalmail.Day(deadline.UTC())
	return renewalCopy{
		title: "Payment failed", subject: "Paperboat: payment failed for " + name, heading: "Team payment failed",
		body: fitNoticeName(name, func(n string) string {
			return fmt.Sprintf("Payment for %s failed. If it isn't paid by %s, the team pauses: nobody can reach its machines and tunnels until then.%s", n, day, suffix)
		}),
	}
}

// expiredRenewalCopy says that the grace is over. pausedTunnels is of a personal workspace; a team's Pro has none.
func expiredRenewalCopy(name string, team, canManage bool, pausedTunnels int) renewalCopy {
	if !team {
		then := "This workspace is on Free until it is paid."
		switch {
		case pausedTunnels == 1:
			then = "1 tunnel is paused. Paying brings it back."
		case pausedTunnels > 1:
			then = fmt.Sprintf("%d tunnels are paused. Paying brings them back.", pausedTunnels)
		}
		return renewalCopy{
			title: "Pro payment failed", subject: "Paperboat: Pro payment failed", heading: "Your Pro workspace is on Free",
			body: "Pro ended because the payment failed. " + then,
		}
	}
	suffix := ""
	if !canManage {
		suffix = " Ask the owner or a billing admin to pay in Billing."
	}
	return renewalCopy{
		title: "Team payment failed", subject: "Paperboat: team paused for failed payment", heading: "Team paused",
		body: fitNoticeName(name, func(n string) string {
			return fmt.Sprintf("%s is paused because its payment failed. Its machines and tunnels work again as soon as it is paid.%s", n, suffix)
		}),
	}
}

func paidRenewalCopy(name string, team, paused bool) (title, body string) {
	if !team {
		if paused {
			return "Payment received", "Payment succeeded. Pro is active again."
		}
		return "Payment received", "Your payment went through. Pro stays active."
	}
	if paused {
		return "Team payment received", fitNoticeName(name, func(n string) string {
			return fmt.Sprintf("Payment for %s succeeded. Its machines and tunnels work again.", n)
		})
	}
	return "Team payment received", fitNoticeName(name, func(n string) string {
		return fmt.Sprintf("The payment for %s went through. Nothing was interrupted.", n)
	})
}

func renewalNoticeKey(workspaceID, invoiceID, step, account string) string {
	// The tuple can be longer than transactional_mail_outbox's key bound; hashing preserves every component.
	sum := sha256.Sum256([]byte(strings.Join([]string{workspaceID, invoiceID, step, account}, "\x00")))
	return fmt.Sprintf("renewal-payment:%x", sum)
}

func (s *WorkspaceService) sendRenewalNoticeTx(ctx context.Context, tx *db.Tx, workspaceID, invoiceID, step, account, title, body, link string,
	mailTo, subject, heading string, canManage bool) error {
	key := renewalNoticeKey(workspaceID, invoiceID, step, account)
	if !canManage {
		link = ""
	}
	if err := announcements.SystemNoticeTx(ctx, tx, announcements.AudienceUser, account, key, title, body, link, nil); err != nil {
		return err
	}
	if !s.mailEnabled || mailTo == "" {
		return nil
	}
	content := transactionalmail.Content{Heading: heading, Paragraphs: []string{body}}
	if canManage {
		content.Button = &transactionalmail.Button{Label: "Manage billing", URL: strings.TrimRight(s.mail.ConsoleOrigin, "/") + "/billing"}
		content.Why = "You got this because you can manage billing for this workspace."
	} else {
		content.Why = "You got this because you are an admin of this team."
	}
	_, err := transactionalmail.EnqueueOnceTx(ctx, tx, key, transactionalmail.Compose(s.mail, mailTo, subject, content))
	return err
}

func (s *WorkspaceService) noticeRenewalFailureTx(ctx context.Context, tx *db.Tx, workspaceID, invoiceID string, deadline sql.NullTime) error {
	if invoiceID == "" || !deadline.Valid {
		return nil
	}
	recipients, team, err := workspaceNoticeRecipientsTx(ctx, tx, workspaceID, "your Pro workspace")
	if err != nil {
		return err
	}
	for _, r := range recipients {
		copy := failedRenewalCopy(r.name, team, r.canManage, deadline.Time)
		mailTo := r.email
		if !r.verified {
			mailTo = ""
		}
		if err := tryNoticeTx(ctx, tx, workspaceID, "renewal_failed", func(ctx context.Context, tx *db.Tx) error {
			return s.sendRenewalNoticeTx(ctx, tx, workspaceID, invoiceID, "failed", r.account, copy.title, copy.body, "/billing",
				mailTo, copy.subject, copy.heading, r.canManage)
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *WorkspaceService) noticeRenewalPaidTx(ctx context.Context, tx *db.Tx, workspaceID, invoiceID string, paused bool) error {
	if invoiceID == "" {
		return nil
	}
	recipients, team, err := workspaceNoticeRecipientsTx(ctx, tx, workspaceID, "your Pro workspace")
	if err != nil {
		return err
	}
	for _, r := range recipients {
		title, body := paidRenewalCopy(r.name, team, paused)
		if err := tryNoticeTx(ctx, tx, workspaceID, "renewal_paid", func(ctx context.Context, tx *db.Tx) error {
			return s.sendRenewalNoticeTx(ctx, tx, workspaceID, invoiceID, "paid", r.account, title, body, "", "", "", "", r.canManage)
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *WorkspaceService) noticeExpiredRenewal(ctx context.Context, workspaceID string) error {
	// READ COMMITTED: what is read after the tunnel locks is current.
	return s.store.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var pausedTunnels int
		if account, ok := strings.CutPrefix(workspaceID, "personal:"); ok {
			var err error
			if pausedTunnels, err = tunnelsPausedByFreeTx(ctx, tx, account); err != nil {
				return err
			}
		}
		var invoiceID string
		err := tx.QueryRow(ctx, `SELECT renewal_grace_invoice_id FROM paperboat.billing_workspaces w
WHERE id=$1 AND `+unpaidEnd+` AND renewal_grace_expired_invoice_id='' FOR UPDATE`, workspaceID).Scan(&invoiceID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := tryNoticeTx(ctx, tx, workspaceID, "renewal_paused", func(ctx context.Context, tx *db.Tx) error {
			recipients, team, err := workspaceNoticeRecipientsTx(ctx, tx, workspaceID, "your Pro workspace")
			if err != nil {
				return err
			}
			for _, r := range recipients {
				copy := expiredRenewalCopy(r.name, team, r.canManage, pausedTunnels)
				mailTo := r.email
				if !r.verified {
					mailTo = ""
				}
				if err := tryNoticeTx(ctx, tx, workspaceID, "renewal_paused", func(ctx context.Context, tx *db.Tx) error {
					return s.sendRenewalNoticeTx(ctx, tx, workspaceID, invoiceID, "paused", r.account, copy.title, copy.body, "/billing",
						mailTo, copy.subject, copy.heading, r.canManage)
				}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE paperboat.billing_workspaces SET renewal_grace_expired_invoice_id=$2 WHERE id=$1`, workspaceID, invoiceID)
		return err
	})
}

// ReconcileExpiredRenewals checks Stripe before announcing a pause, then records the notice with the same transaction as its
// bell rows and mail outbox. A replay cannot announce a pause twice, and a recovered subscription clears grace first.
func (s *WorkspaceService) ReconcileExpiredRenewals(ctx context.Context, limit int) error {
	if limit <= 0 {
		return nil
	}
	if limit > 128 {
		limit = 128
	}
	rows, err := s.store.SQL().QueryContext(ctx, `SELECT provider_subscription_id,id FROM paperboat.billing_workspaces w
WHERE `+unpaidEnd+` AND renewal_grace_expired_invoice_id=''
ORDER BY renewal_grace_until LIMIT $1`, limit)
	if err != nil {
		return err
	}
	type candidate struct{ subscription, workspace string }
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.subscription, &c.workspace); err != nil {
			rows.Close()
			return err
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	var failures []error
	for _, c := range candidates {
		if _, err := s.reconcileSubscription(ctx, c.subscription, nil); err != nil {
			failures = append(failures, err)
			continue
		}
		if err := s.noticeExpiredRenewal(ctx, c.workspace); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
