package tunnelcert

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// leftNodesSQL finds the certificates still on an own node their workspace no longer uses, once no publication of that certificate runs
// there any more. A restarted edge serves what it kept on its disk, whatever its process and the certificate's state were, so the
// process that runs now is asked, and a node that does not answer when it is back.
const leftNodesSQL = `SELECT e.certificate_id,n.id,n.process_epoch,max(e.edge_assignment_generation)
FROM paperboat.tunnel_certificate_edge_distributions e JOIN paperboat.tunnel_certificate_records c ON c.id=e.certificate_id AND c.expires_at>now()
JOIN paperboat.control_tunnel_nodes n ON n.id=e.edge_node_id
JOIN paperboat.selfhost_installations i ON i.node_id=n.id AND i.capability='tunnel' AND i.scope_kind<>'global'
LEFT JOIN paperboat.tunnels t ON t.id=c.tunnel_id LEFT JOIN paperboat.preview_leases p ON p.id=c.preview_id
CROSS JOIN LATERAL (SELECT coalesce(t.owner_team_id,p.owner_team_id) AS team) o
WHERE n.last_heartbeat_at>now()-interval '15 seconds'
 AND NOT paperboat.selfhost_node_usable_v1(i.id,CASE WHEN o.team IS NULL THEN 'account' ELSE 'team' END,coalesce(o.team,c.account_id))
 AND NOT EXISTS (SELECT 1 FROM paperboat.tunnel_route_ready_edges_v1 r WHERE r.tunnel_id=c.tunnel_id AND r.route_id=c.route_id AND r.edge_node_id=n.id)
 AND NOT EXISTS (SELECT 1 FROM paperboat.preview_routes r WHERE r.preview_id=c.preview_id AND r.edge_node_id=n.id AND r.expires_at>now()
  AND r.state IN ('pending','admitted','edge_ready','ready'))
GROUP BY e.certificate_id,n.id ORDER BY e.certificate_id,n.id LIMIT $1`

type leftNode struct {
	certificate string
	target      DistributionTarget
}

// takeOffLeftNodes removes the certificates of a workspace from the own nodes it stopped using. "Retire" would be refused by the
// edge, which only drops a certificate in use for a newer one. What we remember of the copy goes with it, so that the same
// certificate can be put there again when the workspace comes back.
func (d *SQLDistributor) takeOffLeftNodes(ctx context.Context, limit int) (int, error) {
	revoker, ok := d.transport.(EdgeCertificateRevocationTransport)
	if !ok {
		return 0, fmt.Errorf("%w: edge transport does not support terminal revocation", ErrDistributionUnavailable)
	}
	rows, err := d.db.Pool().Query(ctx, leftNodesSQL, limit)
	if err != nil {
		return 0, err
	}
	left, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (leftNode, error) {
		var n leftNode
		var generation int64
		err := row.Scan(&n.certificate, &n.target.NodeID, &n.target.ProcessEpoch, &generation)
		n.target.Generation = uint64(generation)
		return n, err
	})
	if err != nil {
		return 0, err
	}
	taken := 0
	var failed error
	for _, n := range left {
		if err := d.takeOff(ctx, revoker, n); err != nil {
			failed = errors.Join(failed, fmt.Errorf("take a certificate off node %s: %w", n.target.NodeID, err))
			continue
		}
		taken++
	}
	return taken, failed
}

func (d *SQLDistributor) takeOff(ctx context.Context, revoker EdgeCertificateRevocationTransport, n leftNode) error {
	row, err := d.db.Queries().GetTunnelCertificateV1(ctx, n.certificate)
	if err != nil {
		return err
	}
	certificate := storedFromSQL(row)
	certificate.State = StateActive // as RevokeCertificate: the message names a certificate that ended too
	if err = revoker.Revoke(ctx, certificate, n.target); err != nil {
		return err
	}
	return d.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM paperboat.tunnel_certificate_distribution_actions WHERE edge_node_id=$1 AND message->>'certificate_id'=$2`,
			n.target.NodeID, n.certificate); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM paperboat.tunnel_certificate_edge_distributions WHERE certificate_id=$1 AND edge_node_id=$2 AND edge_assignment_generation<=$3`,
			n.certificate, n.target.NodeID, int64(n.target.Generation))
		return err
	})
}
