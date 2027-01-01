package controlplane

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
)

// meshFreshness is how recent a node's heartbeat must be for the directory to list it: a few missed heartbeats.
const meshFreshness = 60 * time.Second

var errPeersStale = errors.New("the caller is not the current process of a known node")

// managedPeers are Paperboat's other edges, ownPeers a customer's other edges that serve a workspace the caller serves too, each
// with the marks of those workspaces and, for its region, only whether a workspace has both in one: what another customer calls a region
// is not told. The two are never mixed.
const managedPeers = `SELECT n.id AS node,coalesce(n.region,m.region_id) AS region,NULL::text[] AS workspaces FROM control_tunnel_nodes n
 JOIN managed_node_authority m ON m.node_id=n.id AND m.retired_at IS NULL
 JOIN operator_regions region ON region.id=m.region_id AND region.enabled`

const ownPeers = `SELECT other.node_id AS node,
 CASE WHEN bool_or(paperboat.node_region_v1(other.node_id,mine.scope_kind,mine.scope_id)=paperboat.node_region_v1($1,mine.scope_kind,mine.scope_id)) THEN '` + ownRegion + `' ELSE 'other' END AS region,
 array_agg(DISTINCT paperboat.own_workspace_label_v1(mine.scope_kind,mine.scope_id)) AS workspaces
 FROM paperboat.own_edge_members_v1 mine JOIN paperboat.own_edge_members_v1 other ON other.scope_kind=mine.scope_kind AND other.scope_id=mine.scope_id
 WHERE mine.node_id=$1 GROUP BY other.node_id`

// ownRegion is the region an own edge is told as its own.
const ownRegion = "same"

// EdgePeers is the peer directory of one edge node: the other edge nodes (ready or draining, heartbeating, with a registered carrier
// certificate) it may link to for visitor forwarding, each with the pin of the certificate it registered.
// Which those are is the server's to say, from what a workspace's pool holds, never what a node claims (managedPeers, ownPeers). A caller
// that is not the node's current process gets errPeersStale (the edge re-registers).
func (s *EdgeService) EdgePeers(ctx context.Context, nodeID, processEpoch string) (nodemesh.PeersResponse, error) {
	now := s.clock().UTC()
	out := nodemesh.PeersResponse{Peers: []nodemesh.Peer{}, ObservedAt: now}
	var epoch string
	var managed, own bool
	var region sql.NullString
	err := s.store.SQL().QueryRowContext(ctx, `SELECT n.process_epoch, EXISTS(SELECT 1 FROM managed_node_authority m WHERE m.node_id=n.id AND m.retired_at IS NULL),
 EXISTS(SELECT 1 FROM selfhost_installations i WHERE i.node_id=n.id AND i.state='active' AND i.scope_kind<>'global'),
 coalesce(n.region,(SELECT m.region_id FROM managed_node_authority m WHERE m.node_id=n.id))
FROM control_tunnel_nodes n WHERE n.id=$1 AND n.roles @> ARRAY['edge']::text[]`, nodeID).Scan(&epoch, &managed, &own, &region)
	if errors.Is(err, sql.ErrNoRows) || err == nil && epoch != processEpoch {
		return out, errPeersStale
	}
	if err != nil || !managed && !own {
		return out, err
	}
	population := managedPeers
	out.Region = region.String
	if own {
		population, out.Region = ownPeers, ownRegion
	}
	// An own edge no visitor has reached yet has no address here, so it is no peer.
	rows, err := s.store.Pool().Query(ctx, `SELECT n.id, p.region, n.process_epoch, n.carrier_server_spki_sha256, n.state='draining',
 coalesce(CASE WHEN n.public_ingress_verified_at IS NOT NULL THEN coalesce(host(n.public_ingress_ipv4),host(n.public_ingress_ipv6)) END,
  CASE WHEN p.workspaces IS NULL THEN n.carrier_endpoint_host END),
 coalesce(n.public_https_port,443), p.workspaces
FROM (`+population+`) p JOIN control_tunnel_nodes n ON n.id=p.node
WHERE n.roles @> ARRAY['edge']::text[] AND n.state IN ('ready','draining') AND n.id<>$1
 AND n.last_heartbeat_at>$2::timestamptz-make_interval(secs=>$3) AND n.carrier_server_spki_sha256 IS NOT NULL
ORDER BY n.id LIMIT $4`, nodeID, now, meshFreshness.Seconds(), nodemesh.MaxPeers)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var p nodemesh.Peer
		var host sql.NullString
		var port int
		if err := rows.Scan(&p.NodeID, &p.Region, &p.ProcessEpoch, &p.SPKISHA256, &p.Draining, &host, &port, &p.Workspaces); err != nil {
			return out, err
		}
		p.Host, p.Port = host.String, uint16(port)
		// A row the wire cannot carry (no address) is left out, not allowed to fail the directory.
		if p.Validate() == nil {
			out.Peers = append(out.Peers, p)
		}
	}
	return out, rows.Err()
}

func (s *EdgeService) handlePeers(w http.ResponseWriter, r *http.Request) {
	var in nodemesh.PeersRequest
	if !s.decode(w, r, &in) {
		return
	}
	if in.Validate() != nil {
		writeEdgeError(w, r, http.StatusBadRequest, "invalid_request", false, 0)
		return
	}
	out, err := s.EdgePeers(r.Context(), in.NodeID, in.ProcessEpoch)
	if errors.Is(err, errPeersStale) {
		// 409 is the re-register directive, as on a heartbeat of a replaced process.
		writeEdgeError(w, r, http.StatusConflict, "node_observation_stale", false, 0, err)
		return
	}
	if err != nil {
		writeEdgeError(w, r, http.StatusServiceUnavailable, "control_unavailable", true, 1000, err)
		return
	}
	writeEdgeJSON(w, http.StatusOK, out)
}
