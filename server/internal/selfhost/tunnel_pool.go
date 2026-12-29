package selfhost

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/edgeset"
)

// syncTunnelPoolSQL (args: scope kind, scope id, limit) makes a self-hosted-only workspace's tunnel pool every own tunnel server it may
// use: a server enrolled into any region joins by itself and a removed one leaves. Which of them hold its machines is the pair's
// (workspace_edge_set_allows); the others keep the TCP and UDP ports of their region and pass visitors on, so a tunnel keeps its address
// when its region leaves the pair. A workspace on Paperboat's edges has no pool to keep (no row matches).
const syncTunnelPoolSQL = `UPDATE paperboat.selfhost_pool_policies p SET installation_ids=ARRAY(
 SELECT i.id FROM paperboat.selfhost_installations i
 WHERE i.capability='tunnel' AND i.state='active' AND i.claim_complete AND i.scope_kind<>'global'
  AND paperboat.selfhost_node_usable_v1(i.id,p.scope_kind,p.scope_id) ORDER BY i.id LIMIT $3)
WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind=$1 AND p.scope_id=$2`

func syncTunnelPool(ctx context.Context, tx *db.Tx, ws edgeset.Scope) error {
	_, err := tx.Exec(ctx, syncTunnelPoolSQL, ws.Kind, ws.ID, sharesPerScope)
	return err
}

// DomainRequiredError refuses own nodes for a workspace whose TCP and UDP tunnels have no domain to be at there. Its text is for the user.
type DomainRequiredError struct{ Message string }

func (e *DomainRequiredError) Error() string { return e.Message }

// portTaken turns the database's refusal of a pool change (migration 772, at the commit: a tunnel's public port is another tunnel's on
// the servers it would move to; migration 1238: a TCP or UDP tunnel has no domain to be at there) into the sentence it carries for the
// user; any other error passes unchanged.
func portTaken(err error) error {
	var refused *pgconn.PgError
	if errors.As(err, &refused) && refused.ConstraintName == "tunnel_public_ports_owner" {
		return &InvalidPairError{refused.Message}
	}
	if errors.As(err, &refused) && refused.ConstraintName == "tunnel_region_domain" {
		return &DomainRequiredError{refused.Message}
	}
	return err
}
