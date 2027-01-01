// Package backupplan is when the database is backed up and for how long: a setting of the admin panel. Only pbh on the database's
// machine makes backups; it reads the setting straight from the database (installation.BackupPlan).
package backupplan

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"unicode"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/serversettings"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// ErrDeletes means: older backups are deleted, and the admin did not say that this is meant.
var ErrDeletes = errors.New("older backups are deleted")

// Invalid says what cannot be used.
type Invalid string

func (e Invalid) Error() string { return string(e) }

// The state of the backups: whether the plan has anything to do.
const (
	On        = "on"
	Off       = "off"       // the settings file names no place
	Unknown   = "unknown"   // the machine has not reported yet
	Elsewhere = "elsewhere" // pbh does not run the database
	None      = "none"      // no pbh installed this server (make dev, make start): nothing here makes backups
)

// Plan is what the admin panel shows.
type Plan struct {
	installation.BackupPlan
	State string `json:"state"`
}

// WithoutPbh is the plan of a server that pbh did not install: there is nobody to name a place to.
func (p Plan) WithoutPbh() Plan {
	if p.State == Off || p.State == Unknown {
		p.State = None
	}
	return p
}

// Input is what an admin sets.
type Input struct {
	installation.BackupPlan
	// DeleteOlder confirms that backups past a shorter time are deleted.
	DeleteOlder bool `json:"delete_older"`
}

func read(ctx context.Context, q serversettings.Queryer) (installation.BackupPlan, error) {
	plan, _, set, err := serversettings.Get[installation.BackupPlan](ctx, q, installation.BackupPlanSetting)
	if err == nil && !set {
		plan = installation.DefaultBackupPlan
	}
	return plan, err
}

// Read is the plan that holds now.
func Read(ctx context.Context, q serversettings.Queryer) (Plan, error) {
	out := Plan{State: Elsewhere}
	var err error
	if out.BackupPlan, err = read(ctx, q); err != nil {
		return out, err
	}
	var here, on, told bool
	// Its pbh reports a backup state once backups are on.
	if err = q.QueryRow(ctx, `SELECT count(*)>0,coalesce(bool_or(jsonb_typeof(report->'backup')='object'),false),coalesce(bool_and(last_report_at IS NOT NULL),false) FROM paperboat.installation_machines WHERE $1=ANY(parts)`,
		string(installation.Database)).Scan(&here, &on, &told); err != nil {
		return out, fmt.Errorf("read whether there are backups: %w", err)
	}
	switch {
	case on:
		out.State = On
	case here && told:
		out.State = Off
	case here:
		out.State = Unknown
	}
	return out, nil
}

// Save sets the plan for admin.
func Save(ctx context.Context, store *db.DB, admin string, in Input) (Plan, error) {
	plan, err := in.Check()
	if err != nil {
		text := err.Error()
		first, size := utf8.DecodeRuneInString(text)
		return Plan{}, Invalid(string(unicode.ToUpper(first)) + text[size:] + ".")
	}
	err = store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('backup-plan',0))`); err != nil {
			return err
		}
		before, err := read(ctx, tx)
		if err != nil {
			return err
		}
		if plan.KeepDays < before.KeepDays && !in.DeleteOlder {
			return ErrDeletes
		}
		if err = serversettings.SetTx(ctx, tx, installation.BackupPlanSetting, plan, nil, admin); err != nil {
			return err
		}
		var changes []audit.Change
		for _, c := range []audit.Change{
			{Field: "schedule", Before: before.Schedule, After: plan.Schedule},
			{Field: "any_second", Before: strconv.FormatBool(before.AnySecond), After: strconv.FormatBool(plan.AnySecond)},
			{Field: "keep_days", Before: strconv.Itoa(before.KeepDays), After: strconv.Itoa(plan.KeepDays)},
		} {
			if c.Before != c.After {
				changes = append(changes, c)
			}
		}
		return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: admin, ActorType: audit.ActorAdmin, EventType: "backup_plan.changed",
			ResourceType: "backup_plan", ResourceID: "backup-plan", Changes: changes})
	})
	if err != nil {
		return Plan{}, err
	}
	return Read(ctx, store.Pool())
}
