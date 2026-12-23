package planlimits

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// None is the plan of every workspace on a server without billing (config.WithoutPlans): only the hidden safety ceilings apply.
const None Plan = "none"

// NoPlans says that this server has no billing.
func NoPlans() bool { return current.Load().limits.NoPlans }

// ErrAccountInactive refuses a machine of an account that is not active.
var ErrAccountInactive = errors.New("the account is not active")

// Everything is what a server without billing answers where one with billing asks the workspace's plan: a machine for every active
// account up to the safety ceiling, and no traffic allowance.
type Everything struct{}

// ReserveUserMachineSeat admits one more personal machine of an active account.
func (Everything) ReserveUserMachineSeat(ctx context.Context, tx *db.Tx, account string) error {
	var status string
	err := tx.QueryRow(ctx, `SELECT status FROM users WHERE id=$1 FOR UPDATE`, account).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && status != "active" {
		return ErrAccountInactive
	}
	if err != nil {
		return err
	}
	return CheckTx(ctx, tx, Scope{Account: account}, Machines)
}

// CheckWorkspaceBandwidthTx says that no allowance is used up.
func (Everything) CheckWorkspaceBandwidthTx(context.Context, *db.Tx, string, time.Time) (bool, error) {
	return false, nil
}

// DebitWorkspaceBandwidthTx takes the bytes from no allowance.
func (Everything) DebitWorkspaceBandwidthTx(_ context.Context, _ *db.Tx, _ string, bytes int64, _ time.Time) (int64, bool, error) {
	return bytes, false, nil
}
