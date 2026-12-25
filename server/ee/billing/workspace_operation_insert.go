package billing

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// insertPendingOperationTx records a new pending provider operation. A second request for the same workspace and
// kind while one is pending (a double-click with a new operation ID, or the same ID racing itself) hit
// billing_workspace_operation_pending or the primary key with 23505, which InTx does not retry, and the user saw 503
// billing_unavailable. It is ErrCheckoutPending instead: 409 billing_pending, retry with the same operation ID.
func insertPendingOperationTx(ctx context.Context, tx *db.Tx, key, workspaceID, actor, kind string, hash, ciphertext any) error {
	_, err := tx.Exec(ctx, `INSERT INTO billing_workspace_operations(idempotency_key,workspace_id,actor_user_id,kind,request_hash,state,request_ciphertext) VALUES($1,$2,$3,$4,$5,'pending',$6)`, key, workspaceID, actor, kind, hash, ciphertext)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && (pgErr.ConstraintName == "billing_workspace_operation_pending" || pgErr.ConstraintName == "billing_workspace_operations_pkey") {
		return ErrCheckoutPending
	}
	return err
}
