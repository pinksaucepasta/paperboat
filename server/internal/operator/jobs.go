package operator

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Work that did not finish and waits for an operator: jobs, mails and payments.

type ControlOperation struct {
	ID            string     `json:"id"`
	Type          string     `json:"type"`
	State         string     `json:"state"`
	Attempts      int32      `json:"attempts"`
	NextAttemptAt *time.Time `json:"next_attempt_at,omitempty"`
	UncertainAt   *time.Time `json:"uncertain_at,omitempty"`
	CompletedAt   *time.Time `json:"completed_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

type ControlOperationPage struct {
	Counted
	Operations []ControlOperation `json:"operations"`
	NextAfter  string             `json:"next_after,omitempty"`
}

func readControlOperations(ctx context.Context, tx *db.Tx, target, after string, limit int) (p ControlOperationPage, err error) {
	f, err := parseFilter(target, "state")
	if err != nil || !oneOf(f["state"], "pending", "running", "succeeded", "failed", "uncertain", "dead_letter") {
		return p, ErrInvalid
	}
	rows := rowSet{from: ` control_operations o WHERE true`}
	if f["state"] != "" {
		rows.and(`o.state=?`, f["state"])
	}
	p.Counted, p.Operations, p.NextAfter, err = newest(ctx, tx, rows, "o.created_at", "o.id",
		`o.operation_type,o.state,o.attempts,o.next_attempt_at,o.uncertain_at,o.completed_at,o.created_at,o.updated_at FROM p JOIN control_operations o ON o.id=p.id`, after, limit,
		func(v *ControlOperation) []any {
			return []any{&v.ID, &v.Type, &v.State, &v.Attempts, &v.NextAttemptAt, &v.UncertainAt, &v.CompletedAt, &v.CreatedAt, &v.UpdatedAt}
		})
	return p, err
}

// BillingOperation is one payment action of a customer at Stripe. WorkspaceID is "personal:<user>" or "team:<team>".
type BillingOperation struct {
	ID                  string     `json:"id"`
	WorkspaceID         string     `json:"workspace_id"`
	Kind                string     `json:"kind"`
	State               string     `json:"state"`
	ProviderAttemptedAt *time.Time `json:"provider_attempted_at,omitempty"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
}

type BillingOperationPage struct {
	Counted
	Operations []BillingOperation `json:"operations"`
	NextAfter  string             `json:"next_after,omitempty"`
}

// readBillingOperations filters: state, and workspace for one customer's page.
func readBillingOperations(ctx context.Context, tx *db.Tx, target, after string, limit int) (p BillingOperationPage, err error) {
	f, err := parseFilter(target, "state", "workspace")
	if err != nil || !oneOf(f["state"], "pending", "succeeded", "failed", "uncertain") {
		return p, ErrInvalid
	}
	rows := rowSet{from: ` billing_workspace_operations o WHERE true`}
	if f["state"] != "" {
		rows.and(`o.state=?`, f["state"])
	}
	if f["workspace"] != "" {
		rows.and(`o.workspace_id=?`, f["workspace"])
	}
	p.Counted, p.Operations, p.NextAfter, err = newest(ctx, tx, rows, "o.created_at", "o.idempotency_key",
		`o.workspace_id,o.kind,o.state,o.provider_attempted_at,o.created_at,o.updated_at FROM p JOIN billing_workspace_operations o ON o.idempotency_key=p.id`, after, limit,
		func(v *BillingOperation) []any {
			return []any{&v.ID, &v.WorkspaceID, &v.Kind, &v.State, &v.ProviderAttemptedAt, &v.CreatedAt, &v.UpdatedAt}
		})
	return p, err
}
