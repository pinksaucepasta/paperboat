package controlplane

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/tunnelrouterules"
)

func (s *EdgeService) ListTunnelEdgeRouteAssignmentsForNodeV1(ctx context.Context, nodeID, processEpoch string, routeIDs ...string) ([]dbsqlc.ListTunnelEdgeRouteAssignmentsForNodeV1Row, error) {
	if !validTunnelEdgeIdentifier(nodeID) || !validTunnelEdgeProcessEpoch(processEpoch) || s == nil || s.store == nil {
		return nil, ErrAssignmentInvalid
	}
	if len(routeIDs) == 0 {
		routeIDs = nil // every route: the query takes an empty list for "none of them"
	}
	rows, err := s.store.Queries().ListTunnelEdgeRouteAssignmentsForNodeV1(ctx, dbsqlc.ListTunnelEdgeRouteAssignmentsForNodeV1Params{
		EdgeNodeID: nodeID, EdgeProcessEpoch: processEpoch, Now: sql.NullTime{Time: s.clock().UTC(), Valid: true}, RouteIds: routeIDs,
	})
	return rows, err
}

func validTunnelEdgeIdentifier(value string) bool {
	if value != strings.TrimSpace(value) || len(value) < 3 || len(value) > 128 {
		return false
	}
	for index, character := range value {
		if (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') || (character >= '0' && character <= '9') || character == '_' || character == '.' || character == ':' || character == '-' {
			if index == 0 && (character < '0' || character > '9') && (character < 'A' || character > 'Z') && (character < 'a' || character > 'z') {
				return false
			}
			continue
		}
		return false
	}
	return true
}

func validTunnelEdgeProcessEpoch(value string) bool {
	if value != strings.TrimSpace(value) || len(value) < 8 || len(value) > 128 {
		return false
	}
	for _, character := range value {
		if (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') || (character >= '0' && character <= '9') || character == '_' || character == '-' {
			continue
		}
		return false
	}
	return true
}

// CanonicalRouteSnapshot is the process-fenced tunnel route snapshot an edge process pulls. An
// engine route (PLAN 3a step 4) rides on the agent's runtime carrier: its machine thumbprint is the
// shared connector thumbprint of the agent's key, the one the edge's durable admission registry
// checks, computed here by the same shared function (connectorprotocol.IdentityThumbprint).
func (s *EdgeService) CanonicalRouteSnapshot(ctx context.Context, nodeID, processEpoch string, routeIDs ...string) ([]map[string]any, error) {
	started := s.clock().UTC()
	rows, err := s.ListTunnelEdgeRouteAssignmentsForNodeV1(ctx, nodeID, processEpoch, routeIDs...)
	if err != nil {
		return nil, err
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		// A route whose machine key or rules cannot be read goes without a thumbprint, and the others go as they are: the
		// edge serves no route without one, and keeps its address and path closed instead of answering from a shorter path.
		if row.MachineIdentityThumbprint == "" {
			key, err := base64url.Decode(row.MachineIdentityPublicKey)
			if err == nil {
				row.MachineIdentityThumbprint, err = connectorprotocol.IdentityThumbprint(ed25519.PublicKey(key))
			}
			if err != nil {
				slog.ErrorContext(ctx, "a tunnel's machine key cannot be read", "error", err.Error(), "route_id", row.RouteID)
				row.MachineIdentityThumbprint = ""
			}
		}
		rules, err := s.store.UnsealRules(row.SealedRules, row.RewriteRules)
		if err != nil {
			slog.ErrorContext(ctx, "tunnel rules cannot be read", "error", err.Error(), "route_id", row.RouteID)
			row.MachineIdentityThumbprint = ""
		}
		row.RewriteRules = rules
		items = append(items, tunnelEdgeRouteJSON(row))
	}
	// Everything committed before this fetch started is in it, or in what the edge holds when it asked for the changes:
	// tunnel pause and deletion wait for that.
	if _, err := s.store.Pool().Exec(ctx, `UPDATE paperboat.control_tunnel_nodes SET tunnel_snapshot_at=$3 WHERE id=$1 AND process_epoch=$2`, nodeID, processEpoch, started); err != nil {
		return nil, err
	}
	// The operations this fetch completes are projected now; a failure here must not fail the edge's
	// snapshot, and the next fetch retries it.
	_ = tunnelv1.RefreshPendingStateOperations(ctx, s.store.Pool(), s.clock().UTC())
	return items, nil
}

func tunnelEdgeRouteJSON(row dbsqlc.ListTunnelEdgeRouteAssignmentsForNodeV1Row) map[string]any {
	// The target is an opaque connector route binding. The edge must open the
	// canonical stream on the authenticated connector; it must never dial the
	// host-local origin address from this projection.
	value := map[string]any{
		"assignment_id":                row.AssignmentID,
		"assignment_generation":        row.AssignmentGeneration,
		"route_id":                     row.RouteID,
		"route_revision":               row.RouteRevision,
		"account_id":                   row.AccountID,
		"host_id":                      row.HostID,
		"machine_identity_public_key":  row.MachineIdentityPublicKey,
		"machine_identity_thumbprint":  row.MachineIdentityThumbprint,
		"tunnel_id":                    row.TunnelID,
		"resource_id":                  row.ResourceID, // the tunnel; tunnel_id names the carrier the route rides
		"connector_id":                 row.ConnectorID,
		"connector_generation":         row.ConnectorGeneration,
		"connector_session_id":         row.ConnectorSessionID,
		"connector_process_generation": row.ConnectorProcessGeneration,
		"config_generation":            row.ConfigGeneration,
		"config_content_hash":          "sha256:" + hex.EncodeToString(row.ConfigContentHash),
		"access_mode":                  row.AccessMode,
		"viewer_policy_generation":     row.ViewerPolicyGeneration,
		"edge_node_id":                 row.EdgeNodeID,
		"edge_process_epoch":           row.EdgeProcessEpoch,
		"edge_failure_domain":          row.EdgeFailureDomain,
		"kind":                         row.Kind,
		"public_host":                  row.PublicHost,
		"match_type":                   row.MatchType,
		"match_hostname":               nullableTunnelEdgeText(row.MatchHostname),
		"wildcard_suffix":              nullableTunnelEdgeText(row.WildcardSuffix),
		"path_prefix":                  nullableTunnelEdgeText(row.PathPrefix),
		"priority":                     row.Priority,
		"temporary":                    row.Temporary,
		"protocol":                     row.Protocol,
		"public_tcp_listener_id":       nullableTunnelEdgeText(row.PublicTcpListenerID),
		"public_tcp_port":              nullableTunnelEdgeInt32(row.PublicTcpPort),
		"entry":                        row.Entry,
		"origin_scheme":                row.OriginScheme,
		"preserve_host":                row.PreserveHost,
		"host_override":                nullableTunnelEdgeText(row.HostOverride),
		"rewrite_rules":                json.RawMessage(rewriteRulesForEdge(row.RewriteRules)),
		"domain_bindings":              json.RawMessage([]byte(row.DomainBindings)),
		"state":                        row.State,
		"desired_state":                row.RouteDesiredState,
		"observed_state":               row.ObservedState,
		"target": map[string]any{
			"route_id":                     row.RouteID,
			"connector_session_id":         row.ConnectorSessionID,
			"connector_process_generation": row.ConnectorProcessGeneration,
			"config_generation":            row.ConfigGeneration,
		},
	}
	if row.Protocol == "private_tcp" {
		// A private TCP route is an access-only carrier binding with no host, path or priority of its
		// own: the tunnel host, stored catch-all match, default priority and preserve_host are not part of what the edge is
		// told (the edge refuses a private TCP assignment that carries them).
		value["public_host"], value["match_type"], value["priority"], value["preserve_host"] = "", "", 0, false
	}
	if row.ScopedDomainHostname != "" {
		value["public_host"] = row.ScopedDomainHostname
		value["match_type"] = row.ScopedDomainMatchType
		value["match_hostname"] = row.ScopedDomainHostname
		value["wildcard_suffix"] = nil
		if row.ScopedDomainMatchType == "one_label_wildcard" {
			value["match_hostname"] = nil
			value["wildcard_suffix"] = strings.TrimPrefix(row.ScopedDomainHostname, "*.")
		}
	}
	return value
}

// rewriteRulesForEdge is the route's stored rules in canonical form for the edge; a document that no longer
// validates is sent as none rather than failing the whole snapshot.
func rewriteRulesForEdge(raw []byte) []byte {
	rules, err := tunnelrouterules.Decode(raw)
	if err != nil {
		return []byte("{}")
	}
	canonical, err := tunnelrouterules.Canonical(rules)
	if err != nil {
		return []byte("{}")
	}
	return canonical
}

func nullableTunnelEdgeText(value sql.NullString) any {
	if !value.Valid {
		return nil
	}
	return value.String
}

func nullableTunnelEdgeInt32(value sql.NullInt32) any {
	if !value.Valid {
		return nil
	}
	return value.Int32
}
