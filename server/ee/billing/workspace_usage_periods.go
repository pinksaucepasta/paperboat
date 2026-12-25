package billing

import (
	"context"
	"database/sql"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
)

type usagePolicy struct {
	start, end, paidFrom time.Time
	providerEnd          sql.NullTime
	plan                 limits.Plan
	seats                int64 // what the plan's traffic is multiplied by: a paid team's seats, else 1
}

func (p usagePolicy) paid() bool { return p.plan != limits.Free }

// seatBytes is the traffic a month the plan includes now, for each seat.
func (p usagePolicy) seatBytes() int64 { return limits.ForPlan(p.plan).TrafficBytes }

type usageWindow struct {
	start, end, budget  time.Time
	paid                bool
	included, seatBytes sql.NullInt64
}

// workspaceUsagePolicyTx reads the plan the workspace has at that moment. A team without a paid plan has what Free has. A paid team's
// traffic is its plan's times its seats (bought, or an operator's seats override), pooled in the team workspace.
func workspaceUsagePolicyTx(ctx context.Context, tx *db.Tx, id string, at time.Time) (usagePolicy, error) {
	var team sql.NullString
	var start, end, anchor sql.NullTime
	out := usagePolicy{plan: limits.Free, seats: 1}
	var seats int64
	var paid bool
	err := tx.QueryRow(ctx, `SELECT w.team_id,w.period_start,coalesce(billing_workspace_paid_until(w),least(w.period_end,w.updated_at)),w.bandwidth_anchor,p.code IS NOT NULL,w.quantity
FROM billing_workspaces w LEFT JOIN billing_products p
 ON p.code=w.product_code AND p.provider='stripe' AND w.period_start<=$2 AND billing_workspace_paid_until(w)>$2
WHERE w.id=$1 FOR UPDATE OF w`, id, at).Scan(&team, &start, &end, &anchor, &paid, &seats)
	if err != nil {
		return out, err
	}
	out.start = time.Date(at.UTC().Year(), at.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	out.end = out.start.AddDate(0, 1, 0)
	out.providerEnd = end
	if start.Valid && end.Valid && !at.Before(start.Time) && at.Before(end.Time) {
		out.start, out.end = start.Time, end.Time
	}
	if !paid {
		return out, nil
	}
	out.plan = limits.Pro
	if team.Valid {
		if override, ok, err := planlimits.SeatsOverrideTx(ctx, tx, team.String); err != nil {
			return out, err
		} else if ok {
			seats = int64(override)
		}
		out.plan, out.seats = limits.Team, max(seats, 1)
	}
	out.paidFrom = start.Time
	if !anchor.Valid {
		anchor = start
		if _, err = tx.Exec(ctx, `UPDATE billing_workspaces SET bandwidth_anchor=$2 WHERE id=$1`, id, anchor.Time); err != nil {
			return out, err
		}
	}
	out.start, out.end = subscriptionUsageMonth(anchor.Time, at)
	return out, nil
}

// syncIncludedTx makes the current period row carry what the workspace may use now, so every reader of the row (the debit, the
// throttle gate, the operator views) agrees with the overview. More seats and a plan that got more count at once; a plan that got
// less counts from the next period: nobody loses in the middle of a month what it began with.
func syncIncludedTx(ctx context.Context, tx *db.Tx, id string, policy usagePolicy, window *usageWindow) error {
	if window.paid != policy.paid() || !window.end.After(time.Now()) {
		return nil
	}
	seat := max(policy.seatBytes(), window.seatBytes.Int64)
	if window.seatBytes.Valid && window.seatBytes.Int64 == seat && window.included.Valid && window.included.Int64 == seat*policy.seats {
		return nil
	}
	window.seatBytes, window.included = sql.NullInt64{Int64: seat, Valid: true}, sql.NullInt64{Int64: seat * policy.seats, Valid: true}
	_, err := tx.Exec(ctx, `UPDATE billing_workspace_usage_periods SET included_bytes=$4,seat_bytes=$5 WHERE workspace_id=$1 AND period_start=$2 AND period_end=$3`, id, window.start, window.end, window.included, window.seatBytes)
	return err
}

func usageWindowTx(ctx context.Context, tx *db.Tx, id string, policy usagePolicy, at time.Time) (usageWindow, error) {
	var out usageWindow
	// A paid budget has a stable monthly end, independent of partial provider
	// periods. Close its historical segment only when entitlement actually ends.
	if policy.providerEnd.Valid && !at.Before(policy.providerEnd.Time) {
		if _, err := tx.Exec(ctx, `UPDATE billing_workspace_usage_periods SET period_end=$2
WHERE workspace_id=$1 AND paid AND period_start<$2 AND period_end>$2`, id, policy.providerEnd.Time); err != nil {
			return out, err
		}
	}
	rows, err := tx.Query(ctx, `SELECT period_start,period_end,coalesce(budget_start,period_start),paid,included_bytes,seat_bytes
FROM billing_workspace_usage_periods WHERE workspace_id=$1 AND period_start<=$2 AND period_end>$2 FOR UPDATE`, id, at)
	if err != nil {
		return out, err
	}
	count := 0
	for rows.Next() {
		count++
		if err = rows.Scan(&out.start, &out.end, &out.budget, &out.paid, &out.included, &out.seatBytes); err != nil {
			rows.Close()
			return out, err
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	if count > 1 {
		return out, ErrBillingPolicyUnconfigured
	}
	// A Free row covering a moment the workspace is paid ends where the paid entitlement starts: at the paid period's
	// start, or at this moment when the Free row began inside the paid period (a payment after the renewal grace
	// lapsed, B2). The paid window then opens at once with the paid allowance and relay speed, instead of after the
	// Free row ends. Only the latest row is split: a Free row a later row follows is history (the hours before a
	// payment that the webhook already split, see reconcileSubscriptionWith), and a late report for it stays Free.
	if count == 1 && policy.paid() && !out.paid {
		var later bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM billing_workspace_usage_periods WHERE workspace_id=$1 AND period_start>=$2)`, id, out.end).Scan(&later); err != nil {
			return out, err
		}
		split := policy.paidFrom
		if !out.start.Before(split) {
			split = at.Truncate(time.Microsecond) // the column's precision: a nanosecond-later split is no split
		}
		switch {
		case later:
		case out.start.Before(split):
			if _, err = tx.Exec(ctx, `UPDATE billing_workspace_usage_periods SET period_end=$3 WHERE workspace_id=$1 AND period_start=$2`, id, out.start, split); err != nil {
				return out, err
			}
			count = 0
		default:
			// The Free row began this very instant: replaced while nothing was recorded in it, kept otherwise.
			tag, err := tx.Exec(ctx, `DELETE FROM billing_workspace_usage_periods WHERE workspace_id=$1 AND period_start=$2 AND NOT paid AND consumed_bytes=0 AND observed_bytes=0`, id, out.start)
			if err != nil {
				return out, err
			}
			if tag.RowsAffected() == 1 {
				count = 0
			}
		}
	}
	if count == 1 {
		return out, nil
	}
	out = usageWindow{start: policy.start, end: policy.end, budget: policy.start, paid: policy.paid()}
	if policy.paid() && out.start.Before(policy.paidFrom) {
		out.start = policy.paidFrom
	}
	out.start, err = usagePeriodStartTx(ctx, tx, id, out.start, at)
	if err != nil {
		return out, err
	}
	out.seatBytes = sql.NullInt64{Int64: policy.seatBytes(), Valid: true}
	out.included = sql.NullInt64{Int64: policy.seatBytes() * policy.seats, Valid: true}
	// G-23: the console GET right after Checkout and the Stripe webhook both open the first window. A plain INSERT
	// lost that race with 23505 (503 billing_unavailable). ON CONFLICT DO NOTHING makes the loser converge: a
	// conflicting row this snapshot cannot see aborts with 40001, which InTx retries and the retry then reads the row;
	// a visible one is read back here. Only the creator sends the reset notice.
	tag, err := tx.Exec(ctx, `INSERT INTO billing_workspace_usage_periods(workspace_id,period_start,period_end,included_bytes,paid,budget_start,seat_bytes) VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`, id, out.start, out.end, out.included, out.paid, out.budget, out.seatBytes)
	if err != nil {
		return out, err
	}
	if tag.RowsAffected() == 0 {
		err = tx.QueryRow(ctx, `SELECT period_start,period_end,coalesce(budget_start,period_start),paid,included_bytes,seat_bytes
FROM billing_workspace_usage_periods WHERE workspace_id=$1 AND period_start=$2 AND period_end=$3 FOR UPDATE`, id, out.start, out.end).Scan(&out.start, &out.end, &out.budget, &out.paid, &out.included, &out.seatBytes)
		return out, err
	}
	return out, noticeBandwidthResetTx(ctx, tx, id, out)
}
