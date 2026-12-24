// Package installation is a self-hosted installation as its server knows it: what an admin set in the admin panel, and the
// machines that run its parts.
package installation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Setting reads one setting, or fallback when nobody set it.
func Setting[T any](ctx context.Context, store *db.DB, name string, fallback T) (T, error) {
	var raw []byte
	err := store.Pool().QueryRow(ctx, `SELECT value FROM paperboat.installation_settings WHERE name=$1`, name).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return fallback, nil
	}
	if err != nil {
		return fallback, fmt.Errorf("read the setting %s: %w", name, err)
	}
	var value T
	if err = json.Unmarshal(raw, &value); err != nil {
		return fallback, fmt.Errorf("read the setting %s: %w", name, err)
	}
	return value, nil
}

// SetTx writes one setting for operator, in the transaction that also writes its audit entry.
func SetTx(ctx context.Context, tx *db.Tx, name string, value any, operator string) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("write the setting %s: %w", name, err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO paperboat.installation_settings(name,value,updated_by) VALUES($1,$2,$3)
 ON CONFLICT (name) DO UPDATE SET value=excluded.value,updated_by=excluded.updated_by,updated_at=now()`, name, raw, operator); err != nil {
		return fmt.Errorf("write the setting %s: %w", name, err)
	}
	return nil
}
