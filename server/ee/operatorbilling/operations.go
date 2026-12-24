package operatorbilling

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/operator"
)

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
	operator.Counted
	Operations []BillingOperation `json:"operations"`
	NextAfter  string             `json:"next_after,omitempty"`
}

// readBillingOperations filters: state, and workspace for one customer's page.
func readBillingOperations(ctx context.Context, tx *db.Tx, target, after string, limit int) (p BillingOperationPage, err error) {
	f, err := operator.ParseFilter(target, "state", "workspace")
	if err != nil || !operator.OneOf(f["state"], "pending", "succeeded", "failed", "uncertain") {
		return p, operator.ErrInvalid
	}
	rows := operator.NewRowSet(` billing_workspace_operations o WHERE true`)
	if f["state"] != "" {
		rows.And(`o.state=?`, f["state"])
	}
	if f["workspace"] != "" {
		rows.And(`o.workspace_id=?`, f["workspace"])
	}
	p.Counted, p.Operations, p.NextAfter, err = operator.Newest(ctx, tx, rows, "o.created_at", "o.idempotency_key",
		`o.workspace_id,o.kind,o.state,o.provider_attempted_at,o.created_at,o.updated_at FROM p JOIN billing_workspace_operations o ON o.idempotency_key=p.id`, after, limit,
		func(v *BillingOperation) []any {
			return []any{&v.ID, &v.WorkspaceID, &v.Kind, &v.State, &v.ProviderAttemptedAt, &v.CreatedAt, &v.UpdatedAt}
		})
	return p, err
}
