package installation

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// MaxLockedBytes bounds the sealed keys and settings, as the table does.
const MaxLockedBytes = 5 << 20

// ErrNoRecovery means pbh has not stored the keys and settings in this database.
var ErrNoRecovery = errors.New("this database does not hold the keys and settings of an installation")

// SaveRecovery stores the keys and settings pbh sealed, replacing the ones before.
func SaveRecovery(ctx context.Context, store *db.DB, locked []byte) error {
	if _, err := store.Pool().Exec(ctx, `INSERT INTO paperboat.installation_recovery(locked) VALUES($1)
 ON CONFLICT (only_row) DO UPDATE SET locked=excluded.locked,updated_at=now()`, locked); err != nil {
		return fmt.Errorf("store the locked keys and settings: %w", err)
	}
	return nil
}

// Recovery reads what SaveRecovery stored.
func Recovery(ctx context.Context, store *db.DB) ([]byte, error) {
	var locked []byte
	err := store.Pool().QueryRow(ctx, `SELECT locked FROM paperboat.installation_recovery`).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoRecovery
	}
	if err != nil {
		return nil, fmt.Errorf("read the locked keys and settings: %w", err)
	}
	return locked, nil
}
