// Package logdays is how long a server without plans keeps its audit log and its network log: a setting of the admin panel
// (serversettings), read at every use. With plans, each plan has its own times and there is no such setting.
package logdays

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/serversettings"
)

const (
	setting = "log_days"
	day     = 24 * time.Hour
	// MinimumAudit is the shortest audit log: the database refuses to delete anything younger.
	MinimumAudit = int(config.MinimumAuditRetention / day)
	// Maximum is the longest either log is kept.
	Maximum = 3650
)

// ErrDeletes means: a shorter time deletes entries, and the admin did not say that this is meant.
var ErrDeletes = errors.New("a shorter time deletes older entries")

// Invalid says which time cannot be used.
type Invalid string

func (e Invalid) Error() string { return string(e) }

// Days are both times, in days.
type Days struct {
	Audit   int `json:"audit_days"`
	Network int `json:"network_days"`
}

// Input is what an admin sets.
type Input struct {
	Days
	// DeleteOlder confirms that entries past a shorter time are deleted.
	DeleteOlder bool `json:"delete_older"`
}

func (d Days) check() error {
	switch {
	case d.Audit < MinimumAudit || d.Audit > Maximum:
		return Invalid(fmt.Sprintf("Keep the audit log for %d to %d days.", MinimumAudit, Maximum))
	case d.Network < 1 || d.Network > Maximum:
		return Invalid(fmt.Sprintf("Keep the network log for 1 to %d days.", Maximum))
	case d.Network > d.Audit:
		return Invalid("The network log cannot be kept longer than the audit log.")
	}
	return nil
}

// Read is what holds now: what an admin set, else the server's defaults (b, of a server without plans).
func Read(ctx context.Context, q serversettings.Queryer, b config.Business) (Days, error) {
	days, _, set, err := serversettings.Get[Days](ctx, q, setting)
	if err == nil && !set {
		days = Days{Audit: int(b.AuditRetentionTeam / day), Network: int(b.FlowRetentionTeam / day)}
	}
	return days, err
}

// Current is b with the times that hold now. With plans it is b.
func Current(ctx context.Context, q serversettings.Queryer, b config.Business) (config.Business, error) {
	if !b.OwnTimes {
		return b, nil
	}
	days, err := Read(ctx, q, b)
	if err != nil {
		return b, err // whoever deletes by these times must stop, never fall back to a shorter default
	}
	return b.WithLogTimes(time.Duration(days.Audit)*day, time.Duration(days.Network)*day), nil
}

// Save sets both times for admin. Entries past a shorter time are deleted within minutes, by the servers' own pruning.
func Save(ctx context.Context, store *db.DB, b config.Business, admin string, in Input) (Days, error) {
	if err := in.check(); err != nil {
		return Days{}, err
	}
	return in.Days, store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('log-days',0))`); err != nil {
			return err
		}
		before, err := Read(ctx, tx, b)
		if err != nil {
			return err
		}
		if (in.Audit < before.Audit || in.Network < before.Network) && !in.DeleteOlder {
			return ErrDeletes
		}
		if err = serversettings.SetTx(ctx, tx, setting, in.Days, nil, admin); err != nil {
			return err
		}
		var changes []audit.Change
		for _, c := range []struct {
			field         string
			before, after int
		}{{"audit_days", before.Audit, in.Audit}, {"network_days", before.Network, in.Network}} {
			if c.before != c.after {
				changes = append(changes, audit.Change{Field: c.field, Before: strconv.Itoa(c.before), After: strconv.Itoa(c.after)})
			}
		}
		return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: admin, ActorType: audit.ActorAdmin, EventType: "log_days.changed",
			ResourceType: "log_days", ResourceID: "log-days", Changes: changes})
	})
}
