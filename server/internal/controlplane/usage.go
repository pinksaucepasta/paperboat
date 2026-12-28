package controlplane

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/accountingauthority"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
)

var (
	ErrInvalidUsageReport     = errors.New("invalid usage report")
	ErrUsageOperationConflict = errors.New("usage operation conflicts with an existing report")
)

type UsageReport struct {
	AuthorityID   string `json:"authority_id"`
	OperationID   string
	EdgeNodeID    string
	CounterEpoch  string
	EnvironmentID string
	RouteID       string
	RouteRevision int64
	Direction     string
	Bytes         int64
	IntervalStart time.Time
	IntervalEnd   time.Time
}

type UsageReceipt struct {
	Disposition   string
	OperationID   string
	DeltaBytes    int64
	ObservedBytes int64
	Duplicate     bool
}

type ScopedBandwidthDebiter interface {
	DebitWorkspaceBandwidthTx(context.Context, *db.Tx, string, int64, time.Time) (int64, bool, error)
}

type BandwidthDebiter interface {
	DebitEnvironmentBandwidthTx(context.Context, *db.Tx, string, int64, time.Time) (granted int64, exhausted bool, err error)
}

func ReconcileUsageWithBandwidth(ctx context.Context, store *db.DB, report UsageReport, now time.Time, debiter BandwidthDebiter) (UsageReceipt, error) {
	return reconcileUsage(ctx, store, report, now, debiter, nil)
}

// reconcileUsage counts what a report adds to its counter. Reports carry running totals, so a replay, or a report that arrives
// after a later one, is not above the counter and changes nothing: no receipt per report is needed.
func reconcileUsage(ctx context.Context, store *db.DB, report UsageReport, now time.Time, debiter BandwidthDebiter, scoped ScopedBandwidthDebiter) (UsageReceipt, error) {
	if err := validateUsageReport(report); err != nil {
		return UsageReceipt{}, err
	}
	result := UsageReceipt{Disposition: "accounted", OperationID: report.OperationID, ObservedBytes: report.Bytes}
	late := scoped != nil && now.Sub(report.IntervalEnd) > accountingauthority.DeliveryWindow
	if late {
		result.Disposition = "expired_not_billed"
	}
	// READ COMMITTED, not SERIALIZABLE: the rows every edge of one machine or workspace shares (bandwidth
	// period, topups) are updated by row-locked atomic statements, so concurrent reports queue on the row
	// lock and read its latest value instead of aborting each other with a serialization failure (8 edges
	// plus heartbeats exhausted ten serializable retries and answered 503). The counter row is created and
	// locked before its delta is read, so the same report twice at once counts once.
	err := store.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// The row must exist before it is locked: two concurrent first reports of one counter would otherwise
		// both read no row and both count the whole value as new.
		if _, err := tx.Exec(ctx, `INSERT INTO control_usage_counters (authority_id, edge_node_id, counter_epoch, environment_id, route_id, route_revision, direction, bytes, observed_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,0,$8) ON CONFLICT (edge_node_id, counter_epoch, environment_id, route_id, direction, authority_id) DO NOTHING`,
			report.AuthorityID, report.EdgeNodeID, report.CounterEpoch, report.EnvironmentID, report.RouteID, report.RouteRevision, report.Direction, now); err != nil {
			return fmt.Errorf("create usage counter: %w", err)
		}
		counter, err := tx.Queries().GetControlUsageCounterForUpdate(ctx, dbsqlc.GetControlUsageCounterForUpdateParams{
			EdgeNodeID: report.EdgeNodeID, CounterEpoch: report.CounterEpoch, EnvironmentID: report.EnvironmentID,
			RouteID: report.RouteID, Direction: report.Direction, AuthorityID: report.AuthorityID,
		})
		if err != nil {
			return fmt.Errorf("lock usage counter: %w", err)
		}
		delta := max(report.Bytes-counter.Bytes, 0)
		result.DeltaBytes, result.Duplicate = delta, delta == 0
		if delta == 0 {
			return nil
		}
		// A failed lookup (deadline, pool) is retryable, never the permanent 400 the edge dead-letters.
		var workspace, actor sql.NullString
		var open bool
		if err := tx.QueryRow(ctx, `SELECT workspace_id,actor_account_id,admitted_at<=$6 AND retain_until>$7 FROM usage_accounting_authorities WHERE authority_id=$1 AND edge_node_id=$2 AND environment_id=$3 AND route_id=$4 AND route_revision=$5`,
			report.AuthorityID, report.EdgeNodeID, report.EnvironmentID, report.RouteID, report.RouteRevision, report.IntervalEnd, now).Scan(&workspace, &actor, &open); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("look up the usage accounting authority: %w", err)
		}
		if scoped != nil && !late {
			if report.AuthorityID == "" || len(report.AuthorityID) > 512 || report.IntervalEnd.After(now) {
				return invalidUsage("scoped report")
			}
			if !open {
				return invalidUsage("no accounting authority")
			}
			if _, _, err := scoped.DebitWorkspaceBandwidthTx(ctx, tx, workspace.String, delta, report.IntervalEnd); err != nil {
				return err
			}
		}
		if debiter != nil {
			if _, _, err := debiter.DebitEnvironmentBandwidthTx(ctx, tx, report.EnvironmentID, delta, report.IntervalEnd); err != nil {
				return fmt.Errorf("debit bandwidth: %w", err)
			}
		}
		// Kept from when it last counted (config.Retention.UsageReceipts), so the replay of a late report still finds it.
		if _, err := tx.Queries().UpsertControlUsageCounter(ctx, dbsqlc.UpsertControlUsageCounterParams{
			EdgeNodeID: report.EdgeNodeID, CounterEpoch: report.CounterEpoch, EnvironmentID: report.EnvironmentID,
			RouteID: report.RouteID, RouteRevision: report.RouteRevision, Direction: report.Direction, AuthorityID: report.AuthorityID,
			Bytes: report.Bytes, ObservedAt: now,
		}); err != nil {
			return fmt.Errorf("advance usage counter: %w", err)
		}
		if _, err := tx.Exec(ctx, `SELECT paperboat.record_edge_bandwidth($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, report.OperationID, workspace, actor,
			report.EdgeNodeID, report.RouteID, report.RouteRevision, report.Direction, delta, report.IntervalStart, report.IntervalEnd, report.AuthorityID); err != nil {
			return fmt.Errorf("record resource bandwidth: %w", err)
		}
		return nil
	})
	if err != nil {
		return UsageReceipt{}, err
	}
	serverdiagnostics.ControlUsageReceipt()
	return result, nil
}

func validateUsageReport(r UsageReport) error {
	for name, value := range map[string]string{"operation_id": r.OperationID, "edge_node_id": r.EdgeNodeID, "counter_epoch": r.CounterEpoch, "environment_id": r.EnvironmentID, "route_id": r.RouteID, "direction": r.Direction} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%w: %s is required", invalidUsage("usage.go:163"), name)
		}
	}
	if r.RouteRevision < 1 || r.Bytes < 0 || (r.Direction != "ingress" && r.Direction != "egress") {
		return fmt.Errorf("%w: invalid counter or direction", invalidUsage("usage.go:167"))
	}
	if r.IntervalStart.IsZero() || r.IntervalEnd.IsZero() || r.IntervalEnd.Before(r.IntervalStart) {
		return fmt.Errorf("%w: invalid interval", invalidUsage("usage.go:170"))
	}
	return nil
}

func ReconcileScopedUsage(ctx context.Context, store *db.DB, report UsageReport, now time.Time, debiter ScopedBandwidthDebiter) (UsageReceipt, error) {
	if debiter == nil {
		return UsageReceipt{}, invalidUsage("usage.go:184")
	}
	return reconcileUsage(ctx, store, report, now, nil, debiter)
}

// invalidUsage is ErrInvalidUsageReport naming the check that refused the report, so a
// refusal is traceable from the log (every report from an edge was refused unseen).
func invalidUsage(site string) error {
	return fmt.Errorf("%w (%s)", ErrInvalidUsageReport, site)
}
