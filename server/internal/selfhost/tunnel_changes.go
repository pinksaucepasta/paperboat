package selfhost

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/edgeset"
	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
)

// EdgePairChange is the pair a workspace now has and what the change did to its tunnels.
type EdgePairChange struct {
	EdgePair
	TunnelChanges
}

// TunnelChanges is what a change of a workspace's regions does to its tunnels.
type TunnelChanges struct {
	// NewAddresses are the TCP and UDP ports whose address changes.
	NewAddresses []NewAddress `json:"new_addresses"`
	// NeedDomain are the web tunnels nobody can reach on the workspace's own nodes until they get a domain of its own: the shared base
	// domain is served by Paperboat's nodes only.
	NeedDomain []LiveItem `json:"need_domain"`
	// NotServed are a team's tunnels on machines of another workspace: those machines hold connections to the nodes of their own workspace
	// only, so no node of the team's reaches them.
	NotServed []LiveItem `json:"not_served"`
}

// NewAddress is one public port that moves. The new address is empty in a preview: its number is known after the change.
type NewAddress struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Protocol   string `json:"protocol"`
	OldRegion  string `json:"old_region"`
	NewRegion  string `json:"new_region"`
	OldAddress string `json:"old_address,omitempty"`
	NewAddress string `json:"new_address,omitempty"`
}

type publicAddress struct{ Route, ID, Name, Protocol, Region, Address string }

// publicAddresses are the public TCP and UDP ports of a workspace's tunnels, running or not.
func publicAddresses(ctx context.Context, tx *db.Tx, ws edgeset.Scope) ([]publicAddress, error) {
	rows, err := tx.Query(ctx, `SELECT r.id,t.id,t.name,r.protocol,coalesce(e.name,''),CASE WHEN e.host<>'' THEN e.host||':'||r.public_tcp_port ELSE '' END
 FROM paperboat.tunnels t JOIN paperboat.tunnel_routes r ON r.tunnel_id=t.id AND r.protocol IN ('tcp','udp') AND r.desired_state<>'deleted'
 LEFT JOIN LATERAL paperboat.tunnel_entry_v1(t.id) e ON true
 WHERE `+tunnelsOfWorkspace+` ORDER BY t.name,t.id,r.id`, ws.Account, workspaceTeam(ws))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[publicAddress])
}

// tunnelsOfWorkspace are those of account $1, or of team $2, that are not over.
const tunnelsOfWorkspace = `($2::text IS NOT NULL OR t.account_id=$1) AND t.owner_team_id IS NOT DISTINCT FROM $2::text AND t.deleted_at IS NULL AND ` + endpoints.UnlapsedTunnel

// tunnelChanges compares with before, after the change is stored in tx. A web tunnel needs a domain by the same rule as its state
// (tunnelv1 health_projection.go, custom_domain_required), and only one that a visitor could reach until now is named.
func tunnelChanges(ctx context.Context, tx *db.Tx, ws edgeset.Scope, before []publicAddress, wasManaged bool) (TunnelChanges, error) {
	out := TunnelChanges{NewAddresses: []NewAddress{}, NeedDomain: []LiveItem{}, NotServed: []LiveItem{}}
	// The numbers move in this deferred trigger (migration 772); without this only at the commit.
	if _, err := tx.Exec(ctx, `SET CONSTRAINTS paperboat.selfhost_policy_public_ports IMMEDIATE`); err != nil {
		return out, err
	}
	after, err := publicAddresses(ctx, tx, ws)
	if err != nil {
		return out, err
	}
	now := make(map[string]publicAddress, len(after))
	for _, a := range after {
		now[a.Route] = a
	}
	for _, old := range before {
		if a := now[old.Route]; a.Address != old.Address || a.Region != old.Region {
			out.NewAddresses = append(out.NewAddresses, NewAddress{ID: old.ID, Name: old.Name, Protocol: old.Protocol, OldRegion: old.Region, NewRegion: a.Region, OldAddress: old.Address, NewAddress: a.Address})
		}
	}
	if !wasManaged {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT t.id,t.name,EXISTS(SELECT 1 FROM paperboat.tunnel_leases l WHERE l.tunnel_id=t.id) FROM paperboat.tunnels t
 WHERE `+tunnelsOfWorkspace+` AND paperboat.workspace_edge_mode($1,$2)='self-hosted-only'
 AND EXISTS(SELECT 1 FROM paperboat.tunnel_routes r WHERE r.tunnel_id=t.id AND r.protocol IN('http','tls') AND r.desired_state='active' AND r.deleted_at IS NULL
  AND NOT EXISTS(SELECT 1 FROM paperboat.tunnel_domains d JOIN paperboat.workspace_domains wd ON wd.id=d.workspace_domain_id AND wd.ownership_state='verified'
   WHERE d.route_id=r.id AND d.account_id=t.account_id AND d.deleted_at IS NULL AND d.conflict_state='clear'))
 ORDER BY t.name,t.id`, ws.Account, workspaceTeam(ws))
	if err != nil {
		return out, err
	}
	if out.NeedDomain, err = pgx.AppendRows(out.NeedDomain, rows, pgx.RowToStructByPos[LiveItem]); err != nil {
		return out, err
	}
	rows, err = tx.Query(ctx, `SELECT t.id,t.name,EXISTS(SELECT 1 FROM paperboat.tunnel_leases l WHERE l.tunnel_id=t.id) FROM paperboat.tunnels t
 JOIN paperboat.user_machines m ON m.id=t.created_by_host_id AND m.owner_team_id IS DISTINCT FROM $2::text
 WHERE `+tunnelsOfWorkspace+` AND $2::text IS NOT NULL AND paperboat.workspace_edge_mode($1,$2)='self-hosted-only' ORDER BY t.name,t.id`, ws.Account, workspaceTeam(ws))
	if err != nil {
		return out, err
	}
	out.NotServed, err = pgx.AppendRows(out.NotServed, rows, pgx.RowToStructByPos[LiveItem])
	return out, err
}
