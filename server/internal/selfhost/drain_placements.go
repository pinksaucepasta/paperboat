package selfhost

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// repinPlacements moves the publications pinned to node off it: all of them in the drain-and-move transaction, after the node is
// marked draining, or only those of one workspace (only) that no longer uses it. In a drain a publication
// pinned to an installation on that node would otherwise have no edge (publication_edge_nodes drops the draining node and
// the pin excludes every other) and its customer DNS would be dropped. Each pin moves to a sibling tunnel installation
// its workspace may use, on another node publication_edge_nodes accepts (live, edge, http2+http3, verified ingress), preferring the drained node's region, then
// the workspace pair's region order, then installation id; domains retarget exactly as SetPlacement does. With no
// sibling (or no verified domain left) the pin stays: there is no other server to serve it.
// shortcut: one transaction for every pin of the node, so a node pinned by thousands of resources is slow; batch then.
func repinPlacements(ctx context.Context, tx *db.Tx, node string, only *Scope) error {
	type pin struct{ tunnel, owner string }
	if only == nil {
		only = &Scope{}
	}
	rows, err := tx.Query(ctx, `SELECT t.id,t.account_id
 FROM paperboat.selfhost_placements p JOIN paperboat.selfhost_installations i ON i.id=p.installation_id
 JOIN paperboat.tunnels t ON t.id=p.resource_id AND p.resource_kind='tunnel'
 WHERE i.node_id=$1 AND CASE $2::text WHEN '' THEN true WHEN 'team' THEN t.owner_team_id=$3 ELSE t.owner_team_id IS NULL AND t.account_id=$3 END
 ORDER BY t.id`, node, only.Kind, only.ID)
	if err != nil {
		return fmt.Errorf("list pinned publications: %w", err)
	}
	var pins []pin
	for rows.Next() {
		var p pin
		if err = rows.Scan(&p.tunnel, &p.owner); err != nil {
			rows.Close()
			return err
		}
		pins = append(pins, p)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	for _, p := range pins {
		var sibling string
		err = tx.QueryRow(ctx, `SELECT i.id FROM paperboat.selfhost_installations i
 JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
 LEFT JOIN paperboat.workspace_edge_sets s ON s.scope_kind=CASE WHEN paperboat.publication_workspace_team('tunnel',$1) IS NULL THEN 'account' ELSE 'team' END
  AND s.scope_id=coalesce(paperboat.publication_workspace_team('tunnel',$1),$2)
 WHERE i.capability='tunnel' AND i.state='active' AND i.claim_complete AND i.scope_kind<>'global' AND i.node_id<>$3
 AND n.state='ready' AND n.ready AND n.drain_deadline IS NULL AND n.last_heartbeat_at>now()-interval '15 seconds' AND n.registry_expires_at>now()
 AND n.roles @> ARRAY['edge']::text[] AND n.transports @> ARRAY['http2','http3']::text[]
 AND n.public_ingress_verified_at IS NOT NULL AND (n.public_ingress_ipv4 IS NOT NULL OR n.public_ingress_ipv6 IS NOT NULL)
 AND paperboat.node_workspace_edge_eligible(i.node_id,$2,paperboat.publication_workspace_team('tunnel',$1))
 ORDER BY (paperboat.node_region_v1(n.id,s.scope_kind,s.scope_id) IS DISTINCT FROM paperboat.node_region_v1($3,s.scope_kind,s.scope_id)),
  coalesce(array_position(s.regions,paperboat.node_region_v1(n.id,s.scope_kind,s.scope_id)),9),i.id LIMIT 1`,
			p.tunnel, p.owner, node).Scan(&sibling)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("find a sibling server for tunnel %s: %w", p.tunnel, err)
		}
		if _, err = setPlacementTx(ctx, tx, p.owner, p.tunnel, &sibling); err != nil {
			if errors.Is(err, ErrPlacementDomainRequired) {
				continue
			}
			return fmt.Errorf("move tunnel %s to a sibling server: %w", p.tunnel, err)
		}
		// The drained node keeps serving this publication until the sibling serves it or the drain deadline passes
		// (selfhost_placement_handoffs, migration 532); DNS already points at the sibling.
		if _, err = tx.Exec(ctx, `DELETE FROM paperboat.selfhost_placement_handoffs WHERE resource_kind='tunnel' AND resource_id=$1 AND until<=now()`, p.tunnel); err != nil {
			return fmt.Errorf("drop expired handoffs of tunnel %s: %w", p.tunnel, err)
		}
		if _, err = tx.Exec(ctx, `INSERT INTO paperboat.selfhost_placement_handoffs(resource_kind,resource_id,from_node_id,until)
 SELECT 'tunnel',$1,id,drain_deadline FROM paperboat.control_tunnel_nodes WHERE id=$2 AND drain_deadline IS NOT NULL
 ON CONFLICT(resource_kind,resource_id,from_node_id) DO UPDATE SET until=excluded.until`, p.tunnel, node); err != nil {
			return fmt.Errorf("record the handoff of tunnel %s: %w", p.tunnel, err)
		}
	}
	return nil
}
