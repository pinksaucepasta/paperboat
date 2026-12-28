package runtimeattachment

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	"github.com/pinksaucepasta/paperboat/shared/strictjson"

	"github.com/pinksaucepasta/paperboat/server/internal/carrierauth"
	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
)

// holderScope is what one holder answer may name, from who asks: a managed edge, or an own edge of customers. The nodes are the same
// population the peer directory lists (controlplane edge_peers.go), so managed and own nodes never see each other.
type holderScope struct {
	nodes   string // the CTE nodes(id, process_epoch), and for an own edge serves(node_id, scope_kind, scope_id)
	runtime bool   // the machines' runtime names are included: browser terminals, on Paperboat's edges only
	held    string // the SQL condition a tunnel t must meet on node x.edge_node_id
	pool    string // the pool of tunnel_public_ports a public number of tunnel t is claimed in
	mark    string // the mark of tunnel t's workspace
}

var managedHolders = holderScope{nodes: `nodes AS MATERIALIZED (
 SELECT n.id, n.process_epoch FROM control_tunnel_nodes n
 JOIN managed_node_authority m ON m.node_id=n.id AND m.retired_at IS NULL
 JOIN operator_regions region ON region.id=m.region_id AND region.enabled
 WHERE n.roles @> ARRAY['edge']::text[] AND n.state IN ('ready','draining'))`,
	runtime: true, held: `true`, pool: `t.entry_region`, mark: `''`}

const tunnelScope = `CASE WHEN t.owner_team_id IS NULL THEN 'account' ELSE 'team' END`

// ownHolders: only tunnels of workspaces the asking edge ($3) serves, and only on nodes that serve the same workspace.
var ownHolders = holderScope{nodes: `serves AS MATERIALIZED (
 SELECT other.node_id,other.scope_kind,other.scope_id FROM paperboat.own_edge_members_v1 mine
 JOIN paperboat.own_edge_members_v1 other ON other.scope_kind=mine.scope_kind AND other.scope_id=mine.scope_id WHERE mine.node_id=$3
), nodes AS MATERIALIZED (
 SELECT n.id, n.process_epoch FROM control_tunnel_nodes n
 WHERE n.id IN (SELECT node_id FROM serves) AND n.roles @> ARRAY['edge']::text[] AND n.state IN ('ready','draining'))`,
	held: `EXISTS(SELECT 1 FROM serves s WHERE s.node_id=x.edge_node_id AND s.scope_kind=` + tunnelScope + ` AND s.scope_id=coalesce(t.owner_team_id,t.account_id))`,
	pool: tunnelScope + `||':'||coalesce(t.owner_team_id,t.account_id)||':'||t.entry_region`,
	mark: `paperboat.own_workspace_label_v1(` + tunnelScope + `,coalesce(t.owner_team_id,t.account_id))`}

// liveEndpoint is an endpoint that should be served now: endpoints.liveEndpoint, without a temporary tunnel whose lease ended
// or ran out and which is not deleted yet.
const liveEndpoint = `e.desired_state='active' AND EXISTS(SELECT 1 FROM tunnels t WHERE t.id=e.tunnel_id AND t.desired_state='active' AND t.deleted_at IS NULL AND (t.expires_at IS NULL OR t.expires_at>now()) AND ` + endpoints.UnlapsedTunnel + `)`

// heldKeys are (holder key, node id) pairs over the scope's edge nodes, from the rows Service.Pull (the runtime route of each
// carrier: its hostname) and the edge route snapshot (the tunnel routes riding on carriers) read for one node, here for
// all of them (a tunnel route's custom domains too). A key is a hostname, nodemesh.TCPKey for a public raw TCP tunnel
// route, or nodemesh.WildcardKey(suffix) for a one-label wildcard route or domain; a private TCP route has none. strict adds what those pulls apply short of carrier validity (the carrier, the
// assignment observed ready, the endpoint live) and the carrier's identity as route and epoch columns, for the caller to check
// runtime_carrier_valid once per carrier; without it the pairs are the cheap superset the key page is cut from.
func heldKeys(scope holderScope, strict bool) string {
	runtimeCols, endpointCols, carrier, endpointLive := "", "", "", ""
	if strict {
		runtimeCols, endpointCols = ", a.route_id AS route, a.edge_process_epoch AS epoch", ", a.route_id AS route, a.edge_process_epoch AS epoch"
		carrier = `JOIN runtime_carrier_attachments a ON a.machine_id=e.agent_machine_id AND a.edge_node_id=x.edge_node_id
 AND a.edge_process_epoch=x.edge_process_epoch AND a.session_id=x.carrier_session_id AND a.drain_until IS NULL`
		endpointLive = ` AND x.observed_ready AND ` + liveEndpoint
	}
	runtimeNames := ""
	if scope.runtime {
		runtimeNames = `SELECT lower(a.admission->>'hostname') COLLATE "C" AS key, a.edge_node_id AS node, '' AS mark` + runtimeCols + `
 FROM runtime_carrier_attachments a JOIN nodes n ON n.id=a.edge_node_id AND n.process_epoch=a.edge_process_epoch
 WHERE a.admission->>'hostname' IS NOT NULL AND a.drain_until IS NULL
UNION ALL
`
	}
	return runtimeNames + `SELECT names.key COLLATE "C" AS key, x.edge_node_id AS node, ` + scope.mark + ` AS mark` + endpointCols + `
 FROM endpoint_edge_assignments x JOIN nodes n ON n.id=x.edge_node_id AND n.process_epoch=x.edge_process_epoch
 JOIN endpoint_routes r ON r.id=x.route_id JOIN endpoints e ON e.id=x.endpoint_id JOIN tunnels t ON t.id=e.tunnel_id
 LEFT JOIN tunnel_routes tr ON tr.id=r.tunnel_route_id ` + carrier + `
 CROSS JOIN LATERAL (
  SELECT CASE WHEN r.protocol IN ('tcp','udp') THEN r.protocol||':'||paperboat.edge_entry_v1(x.edge_node_id,t.account_id,t.owner_team_id,t.entry_region)||':'||tr.public_tcp_port::text ELSE r.hostname END AS key
  UNION ALL
  -- a one-label wildcard route is held under its wildcard key (wildcard_suffix holds the suffix without "*.")
  SELECT '*.'||tr.wildcard_suffix WHERE tr.match_type='one_label_wildcard' AND r.protocol NOT IN ('tcp','udp')
   AND EXISTS(SELECT 1 FROM paperboat.tunnel_has_name(tr.tunnel_id,'*.'||tr.wildcard_suffix))
  UNION ALL
  -- the custom domains the route is also served under (ingressprojection engineTunnelIngressSQL's second publication);
  -- a wildcard domain's hostname is already its "*.suffix" key; a TLS-passthrough route serves exact domains only
  -- (control_plane.sql's domain_bindings), so a wildcard domain on one is not a name this node holds
  SELECT d.hostname FROM tunnel_domains d WHERE tr.protocol IN ('http','tls') AND d.route_id=tr.id AND d.tunnel_id=tr.tunnel_id
   AND d.deleted_at IS NULL AND EXISTS(SELECT 1 FROM paperboat.workspace_domains wd WHERE wd.id=d.workspace_domain_id AND wd.ownership_state='verified') AND d.conflict_state='clear' AND (d.match_type='exact' OR tr.protocol='http' AND d.match_type='one_label_wildcard')
   AND (tr.protocol='http' OR (d.certificate_strategy='none' AND d.certificate_state='not_applicable'))) names
 WHERE x.desired='active' AND ` + scope.held + ` AND r.protocol<>'private_tcp' AND (r.protocol NOT IN ('tcp','udp')
  -- its number is claimed among these edges: a tunnel that moved between Paperboat's and own edges is held only where it is now
  OR EXISTS(SELECT 1 FROM tunnel_public_ports claim WHERE claim.port=tr.public_tcp_port AND claim.pool=` + scope.pool + ` AND claim.released_at IS NULL AND claim.tunnel_id=tr.tunnel_id))` + endpointLive
}

// keyPage is the next limit+1 distinct keys after $1 of the superset: the page's keys, and whether more follow.
func keyPage(scope holderScope) string {
	return `WITH ` + scope.nodes + ` SELECT DISTINCT key FROM (` + heldKeys(scope, false) + `) c WHERE key>$1::text ORDER BY key LIMIT $2`
}

// validHolders groups the keys in ($1, $2] by node once their carrier is valid. runtime_carrier_valid (a plpgsql call of about a
// millisecond) runs once per distinct carrier of the page, never per route: a carrier serves many names (ingressprojection does
// the same). The CTEs are materialized so the planner cannot run the call before the key range cuts the rows.
func validHolders(scope holderScope) string {
	return `WITH ` + scope.nodes + `, cand AS MATERIALIZED (SELECT * FROM (` + heldKeys(scope, true) + `) c WHERE key>$1::text AND key<=$2::text),
live_carrier AS MATERIALIZED (SELECT route,node,epoch FROM (SELECT DISTINCT route,node,epoch FROM cand) d WHERE paperboat.runtime_carrier_valid(route,node,epoch,false))
SELECT c.key, array_agg(DISTINCT c.node ORDER BY c.node), min(c.mark) FROM cand c JOIN live_carrier v ON v.route=c.route AND v.node=c.node AND v.epoch=c.epoch
-- a key two workspaces claim is nobody's
GROUP BY c.key HAVING count(DISTINCT c.mark)=1 ORDER BY c.key`
}

// Holders answers an edge node which nodes hold which keys: one page of at most limit keys after page (the last key of
// the previous page), in key order, with next set when more follow. An own edge is told only of the
// workspaces it serves, each key with its workspace's mark.
// The page is cut from the structural superset first, so the validity checks (plpgsql calls) run only for the page's keys; a
// page can therefore hold fewer than limit keys, even none, and still have a next.
func (s *Service) Holders(ctx context.Context, callerNode, page string, limit int) (holders []nodemesh.Holder, next string, err error) {
	if limit == 0 {
		limit = nodemesh.DefaultHolderPage
	}
	if limit < 0 || limit > nodemesh.MaxHolderPage || callerNode == "" || (page != "" && nodemesh.ValidKey(page) != nil) {
		return nil, "", ErrInvalid
	}
	var managed, own bool
	if err = s.DB.Pool().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM managed_node_authority WHERE node_id=$1 AND retired_at IS NULL),
 EXISTS(SELECT 1 FROM selfhost_installations WHERE node_id=$1 AND state='active' AND scope_kind<>'global')`, callerNode).Scan(&managed, &own); err != nil || !managed && !own {
		return nil, "", err
	}
	scope, asker := managedHolders, []any(nil)
	if own {
		scope, asker = ownHolders, []any{callerNode}
	}
	rows, err := s.DB.Pool().Query(ctx, keyPage(scope), append([]any{page, limit + 1}, asker...)...)
	if err != nil {
		return nil, "", err
	}
	var keys []string
	for rows.Next() {
		var key string
		if err = rows.Scan(&key); err != nil {
			rows.Close()
			return nil, "", err
		}
		keys = append(keys, key)
	}
	rows.Close()
	if err = rows.Err(); err != nil || len(keys) == 0 {
		return nil, "", err
	}
	if len(keys) > limit {
		keys, next = keys[:limit], keys[limit-1]
	}
	rows, err = s.DB.Pool().Query(ctx, validHolders(scope), append([]any{page, keys[len(keys)-1]}, asker...)...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	for rows.Next() {
		var h nodemesh.Holder
		if err = rows.Scan(&h.Name, &h.NodeIDs, &h.Workspace); err != nil {
			return nil, "", err
		}
		// A key the wire cannot carry (a malformed stored hostname) is left out, not allowed to fail the page.
		if h.Validate() == nil {
			holders = append(holders, h)
		}
	}
	return holders, next, rows.Err()
}

// serveHolders is POST nodemesh.HoldersPath: the node bearer is bound to the node and process epoch the body names, as on the
// carrier pull, and the answer is one page of the holder snapshot.
func (h *Handler) serveHolders(w http.ResponseWriter, r *http.Request, raw []byte) {
	var request nodemesh.HoldersRequest
	if strictjson.DecodeResponse(raw, &request, 8) != nil || request.Validate() != nil {
		writeError(w, r, 400, "invalid_request")
		return
	}
	verified := r.Clone(r.Context())
	if len(verified.Header.Values("X-Paperboat-Edge-Process-Epoch")) == 0 {
		verified.Header.Set("X-Paperboat-Edge-Process-Epoch", request.ProcessEpoch)
	}
	edge, err := h.Edge.VerifyLeaseEdgeRequest(r.Context(), verified, raw)
	if err != nil {
		if err == carrierauth.ErrUnauthorized {
			writeError(w, r, 401, "edge_identity_invalid")
		} else {
			serviceError(w, r, err)
		}
		return
	}
	if edge.NodeID != request.NodeID || edge.ProcessEpoch != request.ProcessEpoch {
		writeError(w, r, 401, "edge_identity_invalid")
		return
	}
	holders, next, err := h.Service.Holders(r.Context(), edge.NodeID, request.Page, request.PageLimit())
	if err != nil {
		serviceError(w, r, err)
		return
	}
	if holders == nil {
		holders = []nodemesh.Holder{}
	}
	encoded, err := json.Marshal(nodemesh.HoldersResponse{Holders: holders, Next: next})
	if err != nil || len(encoded) > connectorprotocol.MaximumSnapshotBytes {
		serviceError(w, r, ErrUnavailable)
		return
	}
	_, _ = w.Write(encoded)
}
