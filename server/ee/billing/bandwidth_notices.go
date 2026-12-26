// Package billing implements plans, workspaces and billing on Stripe: Free, Pro and Team subscriptions
// with seat quantities, checkout and portal sessions, trials and grace periods, bandwidth top-ups and
// usage periods, and the webhook handlers that reconcile Stripe's state. Operator products and prices
// are read through the PriceReader. Uncertain provider outcomes are recorded so they can be reconciled
// instead of repeated.
package billing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/announcements"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
)

// BandwidthThrottledEvent is the Activity action shown to the workspace's owner and admins when its fair-use
// bandwidth is used up and its edge and relay traffic slows down.
const BandwidthThrottledEvent = "bandwidth.limit_reached"

// ConfigureNotificationMail supplies the deployment's mail policy. Without it (no mail
// provider key) the Activity event is still recorded and no mail is queued.
func (s *WorkspaceService) ConfigureNotificationMail(policy config.TransactionalMail, enabled bool) {
	s.mail, s.mailEnabled = policy, enabled
}

// planOf is what the workspace's plan includes now: Free's while it is not paid.
func planOf(workspaceID string, paid bool) limits.PlanSet {
	plan := limits.Free
	if paid {
		plan = limits.Pro
		if strings.HasPrefix(workspaceID, "team:") {
			plan = limits.Team
		}
	}
	return limits.ForPlan(plan).PlanSet
}

// speed words a speed for people: "512 kbit/s", "1 Mbit/s".
func speed(mbit float64) string {
	if mbit < 1 {
		return fmt.Sprintf("%g kbit/s", mbit*1000)
	}
	return fmt.Sprintf("%g Mbit/s", mbit)
}

func gigabytes(bytes int64) string { return fmt.Sprintf("%g GB", float64(bytes)/1e9) }

// workspaceAudience is who the bell and the mail of a workspace's notices go to: the account (personal) or the team's
// members. ok is false for an id that is neither.
func workspaceAudience(workspaceID string) (kind, id string, ok bool) {
	prefix, id, found := strings.Cut(workspaceID, ":")
	if !found || id == "" || (prefix != "personal" && prefix != "team") {
		return "", "", false
	}
	if prefix == "team" {
		return announcements.AudienceTeam, id, true
	}
	return announcements.AudienceUser, id, true
}

type workspaceNoticeRecipient struct {
	account, email, name string
	verified, canManage  bool
}

// workspaceNoticeRecipientsTx lists the active recipients of a workspace's billing notices:
// the account owner for personal, or active team members with settings.manage or billing.manage.
func workspaceNoticeRecipientsTx(ctx context.Context, tx *db.Tx, workspaceID, personalName string) ([]workspaceNoticeRecipient, bool, error) {
	kind, id, ok := workspaceAudience(workspaceID)
	if !ok {
		return nil, false, nil
	}
	query := `SELECT u.id,u.primary_email,$2::text,u.email_verified,true
FROM paperboat.users u WHERE u.id=$1 AND u.status='active'`
	args := []any{id, personalName}
	if kind == announcements.AudienceTeam {
		query = `SELECT u.id,u.primary_email,coalesce(nullif(t.display_name,''),t.team_id),u.email_verified,
 team_role_allows(CASE WHEN t.owner_account=u.id THEN 'owner' ELSE m.role END,'billing.manage')
FROM paperboat.teams t
JOIN (SELECT recipient.account_id FROM paperboat.team_member_ids_with_permission($1,'settings.manage') recipient(account_id)
      UNION SELECT recipient.account_id FROM paperboat.team_member_ids_with_permission($1,'billing.manage') recipient(account_id)) recipients ON true
JOIN paperboat.users u ON u.id=recipients.account_id AND u.status='active'
LEFT JOIN paperboat.team_members m ON m.team_id=t.team_id AND m.account_id=u.id AND m.active
WHERE t.team_id=$1 AND t.deleted_at IS NULL ORDER BY u.id`
		args = []any{id}
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var recipients []workspaceNoticeRecipient
	for rows.Next() {
		var r workspaceNoticeRecipient
		if err := rows.Scan(&r.account, &r.email, &r.name, &r.verified, &r.canManage); err != nil {
			return nil, false, err
		}
		recipients = append(recipients, r)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	return recipients, kind == announcements.AudienceTeam, nil
}

// tryNoticeTx isolates a notice write behind a savepoint so a notice failure is logged and reported
// without rolling back the caller's billing state. Context cancellation and serialization conflicts
// still propagate so the outer transaction retries or aborts cleanly.
func tryNoticeTx(ctx context.Context, tx *db.Tx, workspaceID, kind string, fn func(context.Context, *db.Tx) error) error {
	if _, err := tx.Exec(ctx, `SAVEPOINT billing_notice`); err != nil {
		return err
	}
	err := fn(ctx, tx)
	if err == nil {
		_, err = tx.Exec(ctx, `RELEASE SAVEPOINT billing_notice`)
		return err
	}
	if ctx.Err() != nil || db.IsSerializationFailure(err) {
		return err
	}
	if _, rbErr := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT billing_notice`); rbErr != nil {
		return errors.Join(err, rbErr)
	}
	if _, relErr := tx.Exec(ctx, `RELEASE SAVEPOINT billing_notice`); relErr != nil {
		return errors.Join(err, relErr)
	}
	fault := supportreport.CaptureFromContext(ctx, "paperboat-server", "http_billing", "notice", "billing_notice_failed", err)
	slog.WarnContext(fault.LogContext(ctx), "billing: notice could not be written; billing state kept",
		"workspace_id", workspaceID, "notice", kind, "error_type", fmt.Sprintf("%T", err), "error", err.Error())
	return nil
}

// noticeBandwidthWarningTx puts "80% of fair-use bandwidth used" in the workspace's bell, once per allowance period.
func (s *WorkspaceService) noticeBandwidthWarningTx(ctx context.Context, tx *db.Tx, workspaceID string, window usageWindow, allowance int64) error {
	mbit := planOf(workspaceID, window.paid).SlowMbit
	audience, id, ok := workspaceAudience(workspaceID)
	// A delayed usage report can debit a period that is over already: nothing to warn about then.
	if !ok || !window.end.After(time.Now()) {
		return nil
	}
	return tryNoticeTx(ctx, tx, workspaceID, "bandwidth_80", func(ctx context.Context, tx *db.Tx) error {
		return announcements.SystemNoticeTx(ctx, tx, audience, id, "bandwidth-80:"+workspaceID+":"+window.budget.UTC().Format(time.RFC3339),
			"80% of included traffic used",
			fmt.Sprintf("After %s a month through Paperboat's edges and relays, traffic is reduced to %s. Add bandwidth to keep full speed.", gigabytes(allowance), speed(mbit)),
			"/billing", &window.end)
	})
}

// noticeBandwidthResetTx tells a workspace whose previous allowance period ended throttled that full speed is back. It runs
// when the new period's row is created, so it fires once per period, and only after a throttled one.
func noticeBandwidthResetTx(ctx context.Context, tx *db.Tx, workspaceID string, window usageWindow) error {
	audience, id, ok := workspaceAudience(workspaceID)
	if !ok {
		return nil
	}
	var previous sql.NullTime
	if err := tx.QueryRow(ctx, `SELECT max(coalesce(budget_start,period_start)) FROM billing_workspace_usage_periods
WHERE workspace_id=$1 AND coalesce(budget_start,period_start)<$2`, workspaceID, window.budget).Scan(&previous); err != nil || !previous.Valid {
		return err
	}
	var throttled bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.announcements WHERE created_by=$1 AND idempotency_key=$2)`,
		announcements.SystemCreator, "bandwidth-throttled:"+workspaceID+":"+previous.Time.UTC().Format(time.RFC3339)).Scan(&throttled); err != nil || !throttled {
		return err
	}
	ends := time.Now().AddDate(0, 0, 14)
	return tryNoticeTx(ctx, tx, workspaceID, "bandwidth_reset", func(ctx context.Context, tx *db.Tx) error {
		return announcements.SystemNoticeTx(ctx, tx, audience, id, "bandwidth-reset:"+workspaceID+":"+window.budget.UTC().Format(time.RFC3339),
			"Full speed is back", "A new billing period started. Traffic through Paperboat's edges and relays runs at full speed again.", "/billing", &ends)
	})
}

// noticeBandwidthThrottledTx tells a workspace's owner (personal) or owner and admins (team) that edge and relay traffic is slowed,
// once per allowance period: the bell notice, the audit event and each recipient's mail are idempotent on the period, so
// every later debit or retry is a no-op. It runs in the debit's transaction, so a notice exists if and only if the debit
// committed.
func (s *WorkspaceService) noticeBandwidthThrottledTx(ctx context.Context, tx *db.Tx, workspaceID string, window usageWindow, allowance int64) error {
	mbit := planOf(workspaceID, window.paid).SlowMbit
	kind, id, found := strings.Cut(workspaceID, ":")
	// A delayed usage report can debit a period that is over already: its notices would never expire.
	if !found || (kind != "personal" && kind != "team") || id == "" || !window.end.After(time.Now()) {
		return nil
	}
	period := window.budget.UTC().Format(time.RFC3339)
	audience, _, _ := workspaceAudience(workspaceID)
	if err := tryNoticeTx(ctx, tx, workspaceID, "bandwidth_throttled", func(ctx context.Context, tx *db.Tx) error {
		return announcements.SystemNoticeTx(ctx, tx, audience, id, "bandwidth-throttled:"+workspaceID+":"+period,
			fmt.Sprintf("Traffic reduced to %s", speed(mbit)),
			fmt.Sprintf("This workspace used its %s of included traffic (edges and relays together). Full speed returns on %s, or sooner if you add bandwidth. Nothing is cut off.", gigabytes(allowance), window.end.UTC().Format("2 Jan")),
			"/billing", &window.end)
	}); err != nil {
		return err
	}
	resource := "user"
	if kind == "team" {
		resource = "team"
	}
	if err := audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{
		ActorType: audit.ActorSystem, EventType: BandwidthThrottledEvent, ResourceType: resource, ResourceID: id,
		IdempotencyKey: "bandwidth-throttled:" + workspaceID + ":" + period,
		Metadata:       map[string]any{"workspace": workspaceID, "resets_at": window.end.UTC().Format(time.RFC3339)},
	}); err != nil {
		return err
	}
	if !s.mailEnabled {
		return nil
	}
	return tryNoticeTx(ctx, tx, workspaceID, "bandwidth_throttled_mail", func(ctx context.Context, tx *db.Tx) error {
		recipients, _, err := workspaceNoticeRecipientsTx(ctx, tx, workspaceID, "your personal workspace")
		if err != nil {
			return err
		}
		billing := strings.TrimRight(s.mail.ConsoleOrigin, "/") + "/billing"
		for _, r := range recipients {
			if !r.verified || r.email == "" {
				continue
			}
			if err := tryNoticeTx(ctx, tx, workspaceID, "bandwidth_throttled_mail", func(ctx context.Context, tx *db.Tx) error {
				message := throttledMessage(s.mail, r.email, r.name, speed(mbit), window.end, billing, r.canManage)
				_, err := transactionalmail.EnqueueOnceTx(ctx, tx, "bandwidth-throttled:"+workspaceID+":"+period+":"+r.account, message)
				return err
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

func throttledMessage(policy config.TransactionalMail, address, name, reduced string, fullSpeed time.Time, billingURL string, canManageBilling bool) transactionalmail.Message {
	paragraphs := []string{
		fmt.Sprintf("Traffic through Paperboat's edges and relays for %s is reduced to %s because its included traffic is used up. It is never cut off and never billed extra. Direct machine-to-machine traffic and your own edges and relays are not slowed.", name, reduced),
		fmt.Sprintf("Full speed returns on %s", transactionalmail.Day(fullSpeed.UTC())),
	}
	content := transactionalmail.Content{Heading: "Traffic is reduced", Paragraphs: paragraphs}
	if canManageBilling {
		content.Paragraphs[1] += ", or as soon as you add bandwidth."
		content.Button = &transactionalmail.Button{Label: "Add bandwidth or upgrade", URL: billingURL}
		content.Why = "You got this because you can manage billing for this workspace."
	} else {
		content.Paragraphs[1] += ". Ask the owner or a billing admin to add bandwidth or upgrade."
		content.Why = "You got this because you are an admin of this team."
	}
	return transactionalmail.Compose(policy, address, "Paperboat: traffic reduced", transactionalmail.Content{
		Heading: content.Heading, Paragraphs: content.Paragraphs, Button: content.Button, Why: content.Why,
	})
}
