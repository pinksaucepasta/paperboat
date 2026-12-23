package operator

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Work that did not finish and waits for an operator: jobs and mails.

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
