package selfhost

import (
	"context"
	"database/sql"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/nodedrain"
)

// drainAndMove takes a node out of service and moves its machines off it now (nodedrain.MoveGrace).
func drainAndMove(ctx context.Context, tx *db.Tx, node string) error {
	return nodedrain.Begin(ctx, tx, node, true)
}

func notFoundIsUnauthorized(err error) error {
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows) {
		return ErrUnauthorized
	}
	return err
}
