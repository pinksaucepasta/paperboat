package billing

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
)

type usagePolicy struct {
	start, end, paidFrom time.Time
	providerEnd          sql.NullTime
	paid                 bool
	included             *int64
	teamIncluded         *int64 // a paid team's per-seat allowance times its seats
	seats                int64  // the seats that allowance is for (0: not a paid team)
}

type usageWindow struct {
	start, end, budget time.Time
	paid               bool
	included           sql.NullInt64
}

// workspaceUsagePolicyTx reads the workspace's allowance policy. A paid team's included traffic is perSeat times its seats (bought, or
// an operator's seats override), pooled in the team workspace; teamIncluded carries it so the period row follows a seat change.
func workspaceUsagePolicyTx(ctx context.Context, tx *db.Tx, id string, at time.Time, perSeat int64) (usagePolicy, error) {
	var team, catalog sql.NullString
	var start, end, anchor sql.NullTime
	var seats int64
	var out usagePolicy
	err := tx.QueryRow(ctx, `SELECT w.team_id,w.period_start,coalesce(billing_workspace_paid_until(w),least(w.period_end,w.updated_at)),w.bandwidth_anchor,p.catalog_ref,w.quantity
FROM billing_workspaces w LEFT JOIN billing_products p
 ON p.code=w.product_code AND p.provider='stripe' AND w.period_start<=$2 AND billing_workspace_paid_until(w)>$2
WHERE w.id=$1 FOR UPDATE OF w`, id, at).Scan(&team, &start, &end, &anchor, &catalog, &seats)
	if err != nil {
		return out, err
	}
	policy, err := operatorPolicyTx(ctx, tx)
	if err != nil {
		return out, err
	}
	out.included = policy.PersonalAllowanceBytes
	if team.Valid {
		out.included = policy.TeamAllowanceBytes
	}
	out.start = time.Date(at.UTC().Year(), at.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	out.end = out.start.AddDate(0, 1, 0)
	out.providerEnd = end
	if start.Valid && end.Valid && !at.Before(start.Time) && at.Before(end.Time) {
		out.start, out.end = start.Time, end.Time
	}
	if catalog.Valid {
		var product struct {
			AllowanceBytes *int64 `json:"allowance_bytes"`
		}
		if err = json.Unmarshal([]byte(catalog.String), &product); err != nil {
			return out, err
		}
		if product.AllowanceBytes != nil {
			out.included = product.AllowanceBytes
		}
		out.paid = true
		if team.Valid && perSeat > 0 {
			if override, ok, err := planlimits.SeatsOverrideTx(ctx, tx, team.String); err != nil {
				return out, err
			} else if ok {
				seats = int64(override)
			}
			total := perSeat * max(seats, 1)
			out.included, out.teamIncluded, out.seats = &total, &total, max(seats, 1)
		}
		out.paidFrom = start.Time
		if !anchor.Valid {
			anchor = start
			if _, err = tx.Exec(ctx, `UPDATE billing_workspaces SET bandwidth_anchor=$2 WHERE id=$1`, id, anchor.Time); err != nil {
				return out, err
			}
		}
		out.start, out.end = subscriptionUsageMonth(anchor.Time, at)
	}
	if out.included != nil && *out.included < 0 {
		return out, ErrBillingPolicyUnconfigured
	}
	return out, nil
}

// syncTeamIncludedTx makes the current period row of a paid team carry the allowance its seats give now (a seat change mid-period
// applies at once), so every reader of the row (the debit, the throttle gate, the operator views) agrees with the overview.
func syncTeamIncludedTx(ctx context.Context, tx *db.Tx, id string, policy usagePolicy, window *usageWindow) error {
	if policy.teamIncluded == nil || !window.paid || (window.included.Valid && window.included.Int64 == *policy.teamIncluded) {
		return nil
	}
	window.included = sql.NullInt64{Int64: *policy.teamIncluded, Valid: true}
	_, err := tx.Exec(ctx, `UPDATE billing_workspace_usage_periods SET included_bytes=$4 WHERE workspace_id=$1 AND period_start=$2 AND period_end=$3`, id, window.start, window.end, *policy.teamIncluded)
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
	rows, err := tx.Query(ctx, `SELECT period_start,period_end,coalesce(budget_start,period_start),paid,included_bytes
FROM billing_workspace_usage_periods WHERE workspace_id=$1 AND period_start<=$2 AND period_end>$2 FOR UPDATE`, id, at)
	if err != nil {
		return out, err
	}
	count := 0
	for rows.Next() {
		count++
		if err = rows.Scan(&out.start, &out.end, &out.budget, &out.paid, &out.included); err != nil {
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
	if count == 1 && policy.paid && !out.paid {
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
	out = usageWindow{start: policy.start, end: policy.end, budget: policy.start, paid: policy.paid}
	if policy.paid && out.start.Before(policy.paidFrom) {
		out.start = policy.paidFrom
	}
	out.start, err = usagePeriodStartTx(ctx, tx, id, out.start, at)
	if err != nil {
		return out, err
	}
	if policy.included != nil {
		out.included = sql.NullInt64{Int64: *policy.included, Valid: true}
	}
	// G-23: the console GET right after Checkout and the Stripe webhook both open the first window. A plain INSERT
	// lost that race with 23505 (503 billing_unavailable). ON CONFLICT DO NOTHING makes the loser converge: a
	// conflicting row this snapshot cannot see aborts with 40001, which InTx retries and the retry then reads the row;
	// a visible one is read back here. Only the creator sends the reset notice.
	tag, err := tx.Exec(ctx, `INSERT INTO billing_workspace_usage_periods(workspace_id,period_start,period_end,included_bytes,paid,budget_start) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, id, out.start, out.end, out.included, out.paid, out.budget)
	if err != nil {
		return out, err
	}
	if tag.RowsAffected() == 0 {
		err = tx.QueryRow(ctx, `SELECT period_start,period_end,coalesce(budget_start,period_start),paid,included_bytes
FROM billing_workspace_usage_periods WHERE workspace_id=$1 AND period_start=$2 AND period_end=$3 FOR UPDATE`, id, out.start, out.end).Scan(&out.start, &out.end, &out.budget, &out.paid, &out.included)
		return out, err
	}
	return out, noticeBandwidthResetTx(ctx, tx, id, out)
}
