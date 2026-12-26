package billing

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/announcements"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
)

type renewalRecipient struct {
	account, email, name string
	verified, canManage  bool
}

type renewalCopy struct {
	title, body, subject, heading string
}

func failedRenewalCopy(name string, team, canManage bool, deadline time.Time) renewalCopy {
	out := renewalCopy{
		title: "Pro payment failed", subject: "Paperboat: Pro payment failed", heading: "Payment failed",
		body: fmt.Sprintf("Payment failed. Pro stays until %s, then this workspace is on Free until it is paid.", transactionalmail.Day(deadline.UTC())),
	}
	if team {
		out = renewalCopy{
			title: "Payment failed", subject: "Paperboat: payment failed for " + name, heading: "Team payment failed",
			body: fmt.Sprintf("Payment for %s failed. If it isn't paid by %s, the team pauses: nobody can reach its machines and tunnels until then.", name, transactionalmail.Day(deadline.UTC())),
		}
		if !canManage {
			out.body += " Ask the owner or a billing admin to pay in Billing."
		}
	}
	return out
}

func expiredRenewalCopy(name string, team, canManage bool) renewalCopy {
	out := renewalCopy{
		title: "Pro payment failed", subject: "Paperboat: Pro payment failed", heading: "Your Pro workspace is on Free",
		body: "Payment failed. This workspace is on Free until it is paid.",
	}
	if team {
		out = renewalCopy{
			title: "Team payment failed", subject: "Paperboat: team paused for failed payment", heading: "Team paused",
			body: fmt.Sprintf("%s is paused because its payment failed. Its machines and tunnels work again as soon as it is paid.", name),
		}
		if !canManage {
			out.body += " Ask the owner or a billing admin to pay in Billing."
		}
	}
	return out
}

func renewalRecipientsTx(ctx context.Context, tx *db.Tx, workspaceID string) ([]renewalRecipient, bool, error) {
	kind, id, ok := workspaceAudience(workspaceID)
	if !ok {
		return nil, false, nil
	}
	query := `SELECT u.id,u.primary_email,'your Pro workspace',u.email_verified,true
FROM paperboat.users u WHERE u.id=$1 AND u.status='active'`
	if kind == announcements.AudienceTeam {
		query = `SELECT u.id,u.primary_email,coalesce(nullif(t.display_name,''),t.team_id),u.email_verified,
 team_role_allows(CASE WHEN t.owner_account=u.id THEN 'owner' ELSE m.role END,'billing.manage')
FROM paperboat.teams t
JOIN (SELECT account_id FROM paperboat.team_member_ids_with_permission($1,'settings.manage')
      UNION SELECT account_id FROM paperboat.team_member_ids_with_permission($1,'billing.manage')) recipients ON true
JOIN paperboat.users u ON u.id=recipients.account_id AND u.status='active'
LEFT JOIN paperboat.team_members m ON m.team_id=t.team_id AND m.account_id=u.id AND m.active
WHERE t.team_id=$1 AND t.deleted_at IS NULL ORDER BY u.id`
	}
	rows, err := tx.Query(ctx, query, id)
	if err != nil {
		return nil, false, err
	}
	var recipients []renewalRecipient
	for rows.Next() {
		var r renewalRecipient
		if err := rows.Scan(&r.account, &r.email, &r.name, &r.verified, &r.canManage); err != nil {
			rows.Close()
			return nil, false, err
		}
		recipients = append(recipients, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, false, err
	}
	rows.Close()
	return recipients, kind == announcements.AudienceTeam, nil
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
	recipients, team, err := renewalRecipientsTx(ctx, tx, workspaceID)
	if err != nil {
		return err
	}
	for _, r := range recipients {
		copy := failedRenewalCopy(r.name, team, r.canManage, deadline.Time)
		link := "/billing"
		mailTo := r.email
		if !r.verified {
			mailTo = ""
		}
		if err := s.sendRenewalNoticeTx(ctx, tx, workspaceID, invoiceID, "failed", r.account, copy.title, copy.body, link,
			mailTo, copy.subject, copy.heading, r.canManage); err != nil {
			return err
		}
	}
	return nil
}

func (s *WorkspaceService) noticeRenewalPaidTx(ctx context.Context, tx *db.Tx, workspaceID, invoiceID string) error {
	if invoiceID == "" {
		return nil
	}
	recipients, team, err := renewalRecipientsTx(ctx, tx, workspaceID)
	if err != nil {
		return err
	}
	for _, r := range recipients {
		title, body := "Payment received", "Payment succeeded. Pro is active again."
		if team {
			title = "Team payment received"
			body = fmt.Sprintf("Payment for %s succeeded. Its machines and tunnels work again.", r.name)
		}
		if err := s.sendRenewalNoticeTx(ctx, tx, workspaceID, invoiceID, "paid", r.account, title, body, "", "", "", r.canManage); err != nil {
			return err
		}
	}
	return nil
}

func (s *WorkspaceService) noticeExpiredRenewal(ctx context.Context, workspaceID string) error {
	return s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var invoiceID string
		err := tx.QueryRow(ctx, `SELECT renewal_grace_invoice_id FROM paperboat.billing_workspaces
WHERE id=$1 AND state IN ('past_due','unpaid') AND renewal_grace_until<=now() AND renewal_grace_invoice_id<>''
 AND renewal_grace_expired_invoice_id<>renewal_grace_invoice_id FOR UPDATE`, workspaceID).Scan(&invoiceID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		recipients, team, err := renewalRecipientsTx(ctx, tx, workspaceID)
		if err != nil {
			return err
		}
		for _, r := range recipients {
			copy := expiredRenewalCopy(r.name, team, r.canManage)
			mailTo := r.email
			if !r.verified {
				mailTo = ""
			}
			if err := s.sendRenewalNoticeTx(ctx, tx, workspaceID, invoiceID, "paused", r.account, copy.title, copy.body, "/billing",
				mailTo, copy.subject, copy.heading, r.canManage); err != nil {
				return err
			}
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
	rows, err := s.store.SQL().QueryContext(ctx, `SELECT provider_subscription_id,id FROM paperboat.billing_workspaces
WHERE state IN ('past_due','unpaid') AND provider_subscription_id IS NOT NULL AND renewal_grace_until<=now()
 AND renewal_grace_invoice_id<>'' AND renewal_grace_expired_invoice_id<>renewal_grace_invoice_id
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
