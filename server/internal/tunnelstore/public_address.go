package tunnelstore

import (
	"cmp"
	"context"
	"errors"
	"net"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
)

// Querier matches both a pool and a transaction for read-only endpoint lookups.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// PublicEndpoint describes how a tunnel's public address differs from its durable managed endpoint.
type PublicEndpoint struct {
	ID             string
	SelfHosted     bool
	Port           int
	RegionID       string
	RegionHost     string
	RegionOnline   bool
	Endpoint       string
	DomainRequired bool
	// Taken: the tunnel has ended and its name is another's now, so it is not shown.
	Taken bool
	// MachineAway: the machine of this active tunnel is offline.
	MachineAway bool
}

// Changed is whether the public address differs from the managed endpoint.
func (e PublicEndpoint) Changed() bool { return e.SelfHosted || e.Port != 0 || e.Taken }

// PublicEndpoints loads the details of the tunnels whose public address is changed or whose machine is away.
func PublicEndpoints(ctx context.Context, q Querier, ids []string) (map[string]PublicEndpoint, error) {
	out := make(map[string]PublicEndpoint, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `SELECT t.id,mode.own,coalesce(port.number,0),coalesce(entry.id,''),coalesce(entry.host,''),coalesce(entry.online,false),coalesce((SELECT 'https://'||d.hostname FROM paperboat.tunnel_domains d JOIN paperboat.tunnel_routes route ON route.id=d.route_id WHERE d.tunnel_id=t.id AND d.account_id=t.account_id AND d.deleted_at IS NULL AND EXISTS(SELECT 1 FROM paperboat.workspace_domains wd WHERE wd.id=d.workspace_domain_id AND wd.ownership_state='verified') AND d.conflict_state='clear' AND d.match_type='exact' AND paperboat.tunnel_domain_certificate_serves(d.certificate_state,d.certificate_reference,d.certificate_expires_at) AND route.protocol='http' AND route.desired_state='active' AND route.deleted_at IS NULL ORDER BY d.hostname LIMIT 1),''),EXISTS(SELECT 1 FROM paperboat.tunnel_routes needed WHERE needed.tunnel_id=t.id AND needed.protocol IN('http','tls') AND needed.desired_state='active' AND needed.deleted_at IS NULL AND NOT EXISTS(SELECT 1 FROM paperboat.tunnel_domains d WHERE d.route_id=needed.id AND d.deleted_at IS NULL AND EXISTS(SELECT 1 FROM paperboat.workspace_domains wd WHERE wd.id=d.workspace_domain_id AND wd.ownership_state='verified') AND d.conflict_state='clear' AND d.match_type='exact')),taken.taken,away.id IS NOT NULL FROM paperboat.tunnels t
CROSS JOIN LATERAL (SELECT `+endpoints.EndedTunnel+` AND EXISTS(SELECT 1 FROM paperboat.managed_hostnames m WHERE m.hostname=substring(t.stable_endpoint from 9) AND NOT (m.resource_kind='tunnel' AND m.resource_id=t.id)) AS taken) taken
CROSS JOIN LATERAL (SELECT paperboat.workspace_edge_mode(t.account_id,paperboat.publication_workspace_team('tunnel',t.id))='self-hosted-only' AS own) mode
LEFT JOIN LATERAL (SELECT p.public_tcp_port AS number FROM paperboat.tunnel_routes p WHERE p.tunnel_id=t.id AND p.protocol IN('tcp','udp') AND (p.deleted_at IS NULL OR t.desired_state='deleted')
 AND NOT EXISTS(SELECT 1 FROM paperboat.tunnel_routes web WHERE web.tunnel_id=t.id AND web.protocol IN('http','tls') AND (web.deleted_at IS NULL OR t.desired_state='deleted'))
 ORDER BY p.created_at,p.id LIMIT 1) port ON true
LEFT JOIN LATERAL paperboat.tunnel_entry_v1(t.id) entry ON port.number IS NOT NULL
LEFT JOIN paperboat.user_machines away ON away.id=t.created_by_host_id AND NOT away.online AND t.desired_state='active'
WHERE t.id=ANY($1::text[]) AND (mode.own OR port.number IS NOT NULL OR taken.taken OR away.id IS NOT NULL)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var row PublicEndpoint
		if err := rows.Scan(&row.ID, &row.SelfHosted, &row.Port, &row.RegionID, &row.RegionHost, &row.RegionOnline, &row.Endpoint, &row.DomainRequired, &row.Taken, &row.MachineAway); err != nil {
			return nil, err
		}
		out[row.ID] = row
	}
	return out, rows.Err()
}

// TunnelAddressTx returns the tunnel's address without scheme (host, or host:port for public TCP/UDP).
// Call it before releasing domains or deleting routes when recording end/delete events.
func TunnelAddressTx(ctx context.Context, tx *db.Tx, id string) (string, error) {
	var stable string
	err := tx.QueryRow(ctx, `SELECT stable_endpoint FROM paperboat.tunnels WHERE id=$1`, id).Scan(&stable)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	details, err := PublicEndpoints(ctx, tx, []string{id})
	if err != nil {
		return "", err
	}
	row, found := details[id]
	if !found || !row.Changed() {
		return strings.TrimPrefix(stable, "https://"), nil
	}
	if row.Port != 0 {
		if row.RegionHost == "" && row.SelfHosted {
			return "", nil
		}
		portHost := cmp.Or(row.RegionHost, strings.TrimPrefix(stable, "https://"))
		return net.JoinHostPort(portHost, strconv.Itoa(row.Port)), nil
	}
	if row.Taken && !row.SelfHosted {
		return "", nil
	}
	return strings.TrimPrefix(row.Endpoint, "https://"), nil
}
