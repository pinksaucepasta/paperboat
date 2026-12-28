package billing

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/announcements"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
)

const tunnelLimitsBatch = 100

// FitTunnels makes the tunnels of each personal workspace whose limits changed fit them, and tells the ones whose Pro is
// about to end. When Pro ended, the TCP and UDP tunnels and all but the oldest web tunnels pause; when it is back, however
// that came about, what was paused runs again. One tunnel changes in one transaction that decides again, so a payment, a
// person or another server in between is never overruled, and a run that broke off is taken up by the next.
func (s *WorkspaceService) FitTunnels(ctx context.Context) error {
	tunnels, err := tunnelv1.NewRepository(s.store, "") // adds no domain
	if err != nil {
		return err
	}
	var failed error
	for after, more := "", true; more; {
		changed, err := planlimits.TunnelLimitsChanged(ctx, s.store, after, tunnelLimitsBatch)
		if err != nil {
			return errors.Join(failed, err)
		}
		for _, l := range changed {
			after = l.Account
			if err := s.fitTunnels(ctx, tunnels, l.Account); err != nil {
				failed = errors.Join(failed, fmt.Errorf("fit tunnels to the plan: %w", err))
			}
		}
		more = len(changed) == tunnelLimitsBatch
	}
	return errors.Join(failed, s.warnOfTunnelPauses(ctx))
}

func (s *WorkspaceService) fitTunnels(ctx context.Context, tunnels *tunnelv1.SQLRepository, account string) error {
	var basis string
	var moves []planlimits.TunnelMove
	err := s.store.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		basis, moves = "", nil
		now, ok, err := planlimits.LockTunnelLimitsTx(ctx, tx, account)
		if err != nil || !ok {
			return err
		}
		moves, err = now.TunnelMovesTx(ctx, tx, now.Plan, "")
		if err != nil || len(moves) == 0 && now.Fitted == now.Basis && now.Fitting == "" { // fits
			return err
		}
		basis = now.Basis
		_, err = tx.Exec(ctx, `UPDATE billing_workspaces SET tunnel_basis_next=$2 WHERE user_id=$1 AND team_id IS NULL`, account, basis)
		return err
	})
	if err != nil || basis == "" {
		return err
	}
	var failed error
	for _, move := range moves {
		failed = errors.Join(failed, tunnels.TransitionByPlan(ctx, move.ID, move.Machine, func(ctx context.Context, tx *db.Tx) (string, error) {
			now, ok, err := planlimits.LockTunnelLimitsTx(ctx, tx, account)
			if err != nil || !ok || now.Basis != basis {
				return "", err
			}
			left, err := now.TunnelMovesTx(ctx, tx, now.Plan, move.ID)
			if err != nil || len(left) == 0 {
				return "", err
			}
			if left[0].State == tunnelv1.DesiredPaused { // whoever finishes tells the owner
				_, err = tx.Exec(ctx, `UPDATE billing_workspaces SET tunnels_paused_at=coalesce(tunnels_paused_at,now()) WHERE user_id=$1 AND team_id IS NULL`, account)
			}
			return left[0].State, err
		}))
	}
	if failed != nil {
		return failed // not noted as done: the next run goes on
	}
	return s.store.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		return s.tunnelsFittedTx(ctx, tx, account)
	})
}

// unpaidEnd is a personal workspace (w) whose Pro ended because its payment failed. That is one event with one notice:
// noticeExpiredRenewal's, which says how many tunnels are paused too.
const unpaidEnd = `w.provider_subscription_id IS NOT NULL AND w.state IN ('past_due','unpaid') AND w.renewal_grace_until<=now() AND w.renewal_grace_invoice_id<>''`

// tunnelsPausedByFreeTx is how many tunnels of the account Free pauses, whether FitTunnels has got to them or not. It takes
// the tunnel limit locks, so it comes before any lock on the workspace row.
func tunnelsPausedByFreeTx(ctx context.Context, tx *db.Tx, account string) (int, error) {
	now, ok, err := planlimits.LockTunnelLimitsTx(ctx, tx, account)
	if err != nil || !ok {
		return 0, err
	}
	moves, err := now.TunnelMovesTx(ctx, tx, planlimits.Free, "")
	if err != nil {
		return 0, err
	}
	n, err := planlimits.PausedTunnelsTx(ctx, tx, account)
	for _, move := range moves {
		if move.State == tunnelv1.DesiredPaused {
			n++
		} else {
			n--
		}
	}
	return n, err
}

// tunnelsFittedTx notes that the tunnels fit the limits and says in the bell how many are paused; one mail when some just were.
func (s *WorkspaceService) tunnelsFittedTx(ctx context.Context, tx *db.Tx, account string) error {
	now, ok, err := planlimits.LockTunnelLimitsTx(ctx, tx, account)
	if err != nil || !ok || now.Fitting != now.Basis { // changed again, or done by another server
		return err
	}
	var pausedAt *time.Time
	if err := tx.QueryRow(ctx, `WITH was AS (SELECT id,tunnels_paused_at FROM billing_workspaces WHERE user_id=$1 AND team_id IS NULL)
UPDATE billing_workspaces w SET tunnel_basis=w.tunnel_basis_next,tunnel_basis_next=NULL,tunnels_paused_at=NULL FROM was WHERE w.id=was.id RETURNING was.tunnels_paused_at`, account).Scan(&pausedAt); err != nil {
		return err
	}
	key := "tunnels-paused:" + account
	if _, err := tx.Exec(ctx, `DELETE FROM announcements WHERE created_by=$1 AND idempotency_key=$2`, announcements.SystemCreator, key); err != nil {
		return err
	}
	n, err := planlimits.PausedTunnelsTx(ctx, tx, account)
	if err != nil || n == 0 {
		return err
	}
	if !strings.HasPrefix(now.Fitted, "free") { // Pro just ended
		var unpaid bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM billing_workspaces w WHERE w.user_id=$1 AND w.team_id IS NULL AND `+unpaidEnd+`)`, account).Scan(&unpaid); err != nil || unpaid {
			return err
		}
	}
	body := pausedText(n, strings.HasPrefix(now.Fitted, "pro"))
	if err := announcements.SystemNoticeTx(ctx, tx, announcements.AudienceUser, account, key, "Tunnels paused", body, "/billing", nil); err != nil {
		return err
	}
	if pausedAt == nil {
		return nil
	}
	return s.mailOwnerTx(ctx, tx, account, fmt.Sprintf("%s:%d", key, pausedAt.UnixMicro()), "Tunnels paused", body, "Upgrade")
}

func pausedText(n int, proEnded bool) string {
	why := "because Pro ended"
	if !proEnded {
		why = "because they are over the Free plan's limit"
	}
	if n == 1 {
		return fmt.Sprintf("1 tunnel is paused %s. It starts again by itself when you upgrade.", strings.Replace(why, "they are", "it is", 1))
	}
	return fmt.Sprintf("%d tunnels are paused %s. They start again by themselves when you upgrade.", n, why)
}

// endingPro is a personal workspace (w) whose cancelled Pro ends within three days, or whose payment failed: it ends with the grace.
const endingPro = `w.user_id IS NOT NULL AND w.team_id IS NULL AND w.product_code LIKE 'pro-%' AND billing_workspace_paid_until(w)>now()
 AND (w.state IN ('past_due','unpaid') OR w.cancel_at_period_end AND billing_workspace_paid_until(w)<=now()+interval '3 days')`

const endingProKey = `'pro-ending:'||w.user_id||':'||extract(epoch FROM billing_workspace_paid_until(w))::bigint`

// warnOfTunnelPauses tells, once per end, a workspace whose Pro is about to end which tunnels will pause; nothing when none will.
// A notice whose end was called off (paid, or not cancelled after all) goes.
func (s *WorkspaceService) warnOfTunnelPauses(ctx context.Context) error {
	if _, err := s.store.Pool().Exec(ctx, `DELETE FROM announcements a WHERE a.created_by=$1 AND starts_with(a.idempotency_key,'pro-ending:') AND a.ends_at>now()
 AND NOT EXISTS(SELECT 1 FROM billing_workspaces w WHERE w.user_id=a.audience_value AND `+endingPro+` AND a.idempotency_key=`+endingProKey+`)`, announcements.SystemCreator); err != nil {
		return err
	}
	type ending struct{ Account, Key string }
	var failed error
	for after, more := "", true; more; {
		rows, err := s.store.Pool().Query(ctx, `SELECT w.user_id,`+endingProKey+` FROM billing_workspaces w
WHERE `+endingPro+` AND w.user_id>$2 AND NOT EXISTS(SELECT 1 FROM announcements a WHERE a.created_by=$1 AND a.idempotency_key=`+endingProKey+`)
ORDER BY w.user_id LIMIT $3`, announcements.SystemCreator, after, tunnelLimitsBatch)
		if err != nil {
			return errors.Join(failed, err)
		}
		list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ending])
		if err != nil {
			return errors.Join(failed, err)
		}
		for _, e := range list {
			after = e.Account
			failed = errors.Join(failed, s.store.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
				return s.warnOfTunnelPauseTx(ctx, tx, e.Account, e.Key)
			}))
		}
		more = len(list) == tunnelLimitsBatch
	}
	return failed
}

// warnOfTunnelPauseTx tells one workspace, unless the end key names was paid, moved or is over by the time it has the lock.
func (s *WorkspaceService) warnOfTunnelPauseTx(ctx context.Context, tx *db.Tx, account, key string) error {
	now, ok, err := planlimits.LockTunnelLimitsTx(ctx, tx, account)
	if err != nil || !ok {
		return err
	}
	var ends time.Time
	var unpaid bool
	err = tx.QueryRow(ctx, `SELECT billing_workspace_paid_until(w),w.state IN ('past_due','unpaid') FROM billing_workspaces w
WHERE `+endingPro+` AND w.user_id=$1 AND `+endingProKey+`=$2 AND billing_workspace_paid_until(w)>clock_timestamp()`, account, key).Scan(&ends, &unpaid)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	moves, err := now.TunnelMovesTx(ctx, tx, planlimits.Free, "")
	if err != nil {
		return err
	}
	all, raw := now.On(planlimits.Free)
	body := endingText(moves, all, raw, ends, unpaid)
	if body == "" {
		return nil
	}
	if err := announcements.SystemNoticeTx(ctx, tx, announcements.AudienceUser, account, key, "Pro ends soon", body, "/billing", &ends); err != nil {
		return err
	}
	return s.mailOwnerTx(ctx, tx, account, key, "Pro ends soon", body, "Open billing")
}

// endingText says what will pause when Pro ends, or "" when nothing will.
func endingText(moves []planlimits.TunnelMove, all, raw int, ends time.Time, unpaid bool) string {
	var parts [2]string
	for _, move := range moves {
		switch {
		case move.State != tunnelv1.DesiredPaused:
		case move.Raw && raw == 0:
			parts[0] = "your TCP and UDP tunnels pause"
		case move.Raw:
			parts[0] = fmt.Sprintf("only your %d oldest TCP and UDP tunnels keep running", raw)
		default:
			parts[1] = fmt.Sprintf("only your %d oldest web tunnels keep running", all)
		}
	}
	then := parts[0] + parts[1]
	if parts[0] != "" && parts[1] != "" {
		then = parts[0] + ", and " + parts[1]
	}
	if then == "" {
		return ""
	}
	text := fmt.Sprintf("Pro ends on %s. Then %s. Nothing is deleted.", transactionalmail.Day(ends.UTC()), then)
	if unpaid {
		return "Your payment failed. Unless it is paid, " + text
	}
	return text
}

// mailOwnerTx mails the person a personal workspace belongs to, once per id.
func (s *WorkspaceService) mailOwnerTx(ctx context.Context, tx *db.Tx, account, id, heading, text, button string) error {
	if !s.mailEnabled {
		return nil
	}
	var address string
	err := tx.QueryRow(ctx, `SELECT primary_email FROM users WHERE id=$1 AND status='active' AND email_verified AND primary_email<>''`, account).Scan(&address)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = transactionalmail.EnqueueOnceTx(ctx, tx, id, transactionalmail.Compose(s.mail, address, "Paperboat: "+strings.ToLower(heading[:1])+heading[1:], transactionalmail.Content{
		Heading:    heading,
		Paragraphs: []string{text},
		Button:     &transactionalmail.Button{Label: button, URL: strings.TrimRight(s.mail.ConsoleOrigin, "/") + "/billing"},
		Why:        "You got this because you manage billing for this workspace.",
	}))
	return err
}
