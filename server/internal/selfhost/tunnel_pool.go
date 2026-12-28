package selfhost

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/edgeset"
)

// syncTunnelPoolSQL (args: scope kind, scope id) makes a self-hosted-only workspace's tunnel pool every own tunnel
// server it may use, or, when a person chose the pair, those of its regions: a server enrolled into a region joins the pool by itself
// and a removed one leaves it. A workspace on Paperboat's edges has no pool to keep (no row matches).
// shortcut: the pool is capped at the policy's 32 servers (first 32 by id); raise the policy limit to serve more.
const syncTunnelPoolSQL = `UPDATE paperboat.selfhost_pool_policies p SET installation_ids=ARRAY(
 SELECT i.id FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
 WHERE i.capability='tunnel' AND i.state='active' AND i.claim_complete AND i.scope_kind<>'global'
  AND paperboat.node_region_v1(n.id,p.scope_kind,p.scope_id)=ANY(coalesce(s.regions,ARRAY[paperboat.node_region_v1(n.id,p.scope_kind,p.scope_id)])) AND paperboat.selfhost_node_usable_v1(i.id,p.scope_kind,p.scope_id) ORDER BY i.id LIMIT 32)
FROM (VALUES(1)) one LEFT JOIN paperboat.workspace_edge_sets s ON s.scope_kind=$1 AND s.scope_id=$2 AND s.chosen AND s.mode='self-hosted-only'
WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind=$1 AND p.scope_id=$2`

func syncTunnelPool(ctx context.Context, tx *db.Tx, ws edgeset.Scope) error {
	_, err := tx.Exec(ctx, syncTunnelPoolSQL, ws.Kind, ws.ID)
	return err
}

// portTaken turns the database's refusal of a pool change (migration 772, at the commit: a tunnel's public port is another tunnel's on
// the servers it would move to) into the sentence it carries for the user; any other error passes unchanged.
func portTaken(err error) error {
	var refused *pgconn.PgError
	if errors.As(err, &refused) && refused.ConstraintName == "tunnel_public_ports_owner" {
		return &InvalidPairError{refused.Message}
	}
	return err
}
