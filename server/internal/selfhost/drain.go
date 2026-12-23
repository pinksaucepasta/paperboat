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
	return repinPlacementsOffNode(ctx, tx, node)
}

// changeNodeState changes the node of the actor's own installation id, with the authorization of RemoveScoped. It refuses a managed node
// (the operator drains those) and a node another scope also holds an installation on.
func (s *Service) changeNodeState(ctx context.Context, actor, id string, operator bool, change func(context.Context, *db.Tx, string) error) (string, error) {
	var scope Scope
	err := s.database.SQL().QueryRowContext(ctx, `SELECT scope_kind,scope_id FROM paperboat.selfhost_installations WHERE id=$1 AND state='active'`, id).Scan(&scope.Kind, &scope.ID)
	if err != nil {
		return "", notFoundIsUnauthorized(err)
	}
	// The operator path reads (and so answers for) global installations only: through it, an account's own would drain
	// and then not be found.
	if operator && scope.Kind != "global" {
		return "", ErrUnauthorized
	}
	if _, err = s.authorizeScope(ctx, actor, scope, true, operator); err != nil {
		return "", err
	}
	var node string
	err = s.database.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		err := tx.QueryRow(ctx, `SELECT i.node_id FROM paperboat.selfhost_installations i WHERE i.id=$1 AND i.state='active' AND i.scope_kind=$2 AND i.scope_id=$3
 AND NOT EXISTS(SELECT 1 FROM paperboat.managed_node_authority m WHERE m.node_id=i.node_id)
 AND NOT EXISTS(SELECT 1 FROM paperboat.selfhost_installations o WHERE o.node_id=i.node_id AND o.state='active' AND (o.scope_kind,o.scope_id)<>(i.scope_kind,i.scope_id))
 FOR SHARE OF i`, id, scope.Kind, scope.ID).Scan(&node)
		if err != nil {
			return notFoundIsUnauthorized(err)
		}
		return change(ctx, tx, node)
	})
	if errors.Is(err, nodedrain.ErrNotFound) || errors.Is(err, nodedrain.ErrRetired) {
		return "", ErrInstallationNotFound
	}
	return node, err
}

func notFoundIsUnauthorized(err error) error {
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows) {
		return ErrUnauthorized
	}
	return err
}
