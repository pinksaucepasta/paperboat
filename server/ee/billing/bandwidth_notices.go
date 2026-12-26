// Package billing implements plans, workspaces and billing on Stripe: Free, Pro and Team subscriptions
// with seat quantities, checkout and portal sessions, trials and grace periods, bandwidth top-ups and
// usage periods, and the webhook handlers that reconcile Stripe's state. Operator products and prices
// are read through the PriceReader. Uncertain provider outcomes are recorded so they can be reconciled
// instead of repeated.
package billing

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/announcements"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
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

// noticeBandwidthWarningTx puts "80% of fair-use bandwidth used" in the workspace's bell, once per allowance period.
func (s *WorkspaceService) noticeBandwidthWarningTx(ctx context.Context, tx *db.Tx, workspaceID string, window usageWindow, allowance int64) error {
	mbit := planOf(workspaceID, window.paid).SlowMbit
	audience, id, ok := workspaceAudience(workspaceID)
	// A delayed usage report can debit a period that is over already: nothing to warn about then.
	if !ok || !window.end.After(time.Now()) {
		return nil
	}
	return announcements.SystemNoticeTx(ctx, tx, audience, id, "bandwidth-80:"+workspaceID+":"+window.budget.UTC().Format(time.RFC3339),
		"80% of included traffic used",
		fmt.Sprintf("After %s a month through Paperboat's edges and relays, traffic is reduced to %s. Add bandwidth to keep full speed.", gigabytes(allowance), speed(mbit)),
		"/billing", &window.end)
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
	return announcements.SystemNoticeTx(ctx, tx, audience, id, "bandwidth-reset:"+workspaceID+":"+window.budget.UTC().Format(time.RFC3339),
		"Full speed is back", "A new billing period started. Traffic through Paperboat's edges and relays runs at full speed again.", "/billing", &ends)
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
	if err := announcements.SystemNoticeTx(ctx, tx, audience, id, "bandwidth-throttled:"+workspaceID+":"+period,
		fmt.Sprintf("Traffic reduced to %s", speed(mbit)),
		fmt.Sprintf("This workspace used its %s of included traffic (edges and relays together). Full speed returns on %s, or sooner if you add bandwidth. Nothing is cut off.", gigabytes(allowance), window.end.UTC().Format("2 Jan")),
		"/billing", &window.end); err != nil {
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
	query := `SELECT u.id,u.primary_email,'your personal workspace',true FROM users u WHERE u.id=$1 AND u.status='active' AND u.email_verified AND u.primary_email<>''`
	if kind == "team" {
		query = `SELECT u.id,u.primary_email,coalesce(nullif(t.display_name,''),t.team_id),
 team_role_allows(CASE WHEN t.owner_account=u.id THEN 'owner' ELSE m.role END,'billing.manage')
FROM paperboat.teams t
JOIN (SELECT account_id FROM paperboat.team_member_ids_with_permission($1,'settings.manage')
      UNION SELECT account_id FROM paperboat.team_member_ids_with_permission($1,'billing.manage')) recipients ON true
JOIN paperboat.users u ON u.id=recipients.account_id
LEFT JOIN paperboat.team_members m ON m.team_id=t.team_id AND m.account_id=u.id AND m.active
WHERE t.team_id=$1 AND t.deleted_at IS NULL AND u.email_verified AND u.primary_email<>'' ORDER BY u.id`
	}
	rows, err := tx.Query(ctx, query, id)
	if err != nil {
		return err
	}
	type recipient struct {
		account, address, name string
		canManageBilling       bool
	}
	var recipients []recipient
	for rows.Next() {
		var r recipient
		if err := rows.Scan(&r.account, &r.address, &r.name, &r.canManageBilling); err != nil {
			rows.Close()
			return err
		}
		recipients = append(recipients, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	billing := strings.TrimRight(s.mail.ConsoleOrigin, "/") + "/billing"
	for _, r := range recipients {
		message := throttledMessage(s.mail, r.address, r.name, speed(mbit), window.end, billing, r.canManageBilling)
		if _, err := transactionalmail.EnqueueOnceTx(ctx, tx, "bandwidth-throttled:"+workspaceID+":"+period+":"+r.account, message); err != nil {
			return err
		}
	}
	return nil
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
