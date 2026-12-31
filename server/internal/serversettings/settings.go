// Package serversettings keeps what an admin sets for the whole server in the admin panel, one row per setting. It is read at
// every use, so that every server process follows a change at once.
package serversettings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Queryer is the store's pool or a transaction.
type Queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Get reads one setting and its secret, still sealed. set is false when nobody set it.
func Get[T any](ctx context.Context, q Queryer, name string) (value T, sealed []byte, set bool, err error) {
	var raw []byte
	err = q.QueryRow(ctx, `SELECT value,sealed FROM paperboat.installation_settings WHERE name=$1`, name).Scan(&raw, &sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return value, nil, false, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &value)
	}
	if err != nil {
		return value, nil, false, fmt.Errorf("read the setting %s: %w", name, err)
	}
	return value, sealed, true, nil
}

// SetTx writes one setting for operator, in the transaction that also writes its audit entry. secret is stored encrypted; an
// empty one keeps what is stored.
func SetTx(ctx context.Context, tx *db.Tx, name string, value any, secret []byte, operator string) error {
	raw, err := json.Marshal(value)
	var sealed []byte
	if err == nil && len(secret) > 0 {
		sealed, err = tx.Seal(secret)
	}
	if err == nil {
		_, err = tx.Exec(ctx, `INSERT INTO paperboat.installation_settings AS s(name,value,sealed,updated_by) VALUES($1,$2,$3,$4)
 ON CONFLICT (name) DO UPDATE SET value=excluded.value,sealed=coalesce(excluded.sealed,s.sealed),updated_by=excluded.updated_by,updated_at=now()`, name, raw, sealed, operator)
	}
	if err != nil {
		return fmt.Errorf("write the setting %s: %w", name, err)
	}
	return nil
}

// RemoveTx takes one setting back, with its secret.
func RemoveTx(ctx context.Context, tx *db.Tx, name string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM paperboat.installation_settings WHERE name=$1`, name); err != nil {
		return fmt.Errorf("remove the setting %s: %w", name, err)
	}
	return nil
}
