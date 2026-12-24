package selfhost

import (
	"context"
	"database/sql"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/nodedrain"
)

// drainAndMove takes a node out of service and moves its machines and the publications pinned to it off now (nodedrain.MoveGrace).
func drainAndMove(ctx context.Context, tx *db.Tx, node string) error {
	if err := nodedrain.Begin(ctx, tx, node, true); err != nil {
		return err
	}
	return repinPlacements(ctx, tx, node, nil)
}

func notFoundIsUnauthorized(err error) error {
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows) {
		return ErrUnauthorized
	}
	return err
}
