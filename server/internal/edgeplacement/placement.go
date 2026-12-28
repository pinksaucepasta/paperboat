// Package edgeplacement holds a machine's measured edge preference. Preferences
// affect ordering only; every consumer must independently check live admission.
package edgeplacement

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
	"net"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

var ErrInvalid = errors.New("invalid edge placement")

// Candidates returns the edges this machine holds carriers to (migration 1230, machine_edge_nodes_v1), and to measure only, one that
// visitors can reach of each other region its workspace may use. A machine that is a relay too is
// measured at the relay, once for both. Addresses are for bounded latency probes, never bearer authority.
func Candidates(ctx context.Context, tx *db.Tx, machineID, accountID string, teamID sql.NullString, now time.Time) ([]runtimewire.EdgeCandidate, error) {
	if ctx == nil || tx == nil || connectorprotocol.ValidateIdentifier(accountID) != nil || connectorprotocol.ValidateIdentifier(machineID) != nil || now.IsZero() {
		return nil, ErrInvalid
	}
	rows, err := tx.Query(ctx, `WITH held AS MATERIALIZED (SELECT m.node_id FROM paperboat.machine_edge_nodes_v1($5,$1,$4) m), usable AS MATERIALIZED (
SELECT n.id,n.process_epoch,coalesce(paperboat.node_region_v1(n.id,CASE WHEN $4::text IS NULL THEN 'account' ELSE 'team' END,coalesce($4::text,$1)),'') AS region,coalesce(n.failure_domain,'') AS failure_domain,
 n.carrier_endpoint_host,n.carrier_endpoint_tcp_port,n.id IN (SELECT node_id FROM held) AS held
FROM control_tunnel_nodes n
WHERE n.ready AND n.state='ready' AND n.roles @> ARRAY['edge']::text[]
AND n.transports @> ARRAY['http2','http3']::text[]
AND n.last_heartbeat_at>$2::timestamptz-interval '30 seconds'
AND n.registry_expires_at>$2 AND n.capacity_observed_at>$2::timestamptz-interval '30 seconds'
AND n.drain_deadline IS NULL AND (n.id IN (SELECT node_id FROM held) OR n.public_ingress_verified_at IS NOT NULL AND paperboat.node_workspace_edge_candidate(n.id,$1,$4))
AND n.carrier_endpoint_host IS NOT NULL AND n.carrier_endpoint_tcp_port IS NOT NULL
AND n.carrier_server_spki_sha256 IS NOT NULL AND n.carrier_server_certificate_chain_pem IS NOT NULL
), others AS (
SELECT DISTINCT ON (u.region) u.id FROM usable u WHERE u.region<>'' AND NOT EXISTS(SELECT 1 FROM usable h WHERE h.held AND h.region=u.region)
 ORDER BY u.region,hashtextextended($5||':'||u.id,0)
)
SELECT u.id,u.process_epoch,u.region,u.failure_domain,coalesce(r.host,nullif(paperboat.own_edge_address_v1(u.id),''),u.carrier_endpoint_host),coalesce(r.port,u.carrier_endpoint_tcp_port),NOT u.held,coalesce(r.id,'')
FROM usable u LEFT JOIN LATERAL (SELECT r.id,coalesce(nullif(paperboat.own_edge_address_v1(r.id),''),r.endpoint_host) AS host,r.endpoint_tcp_port AS port
 FROM selfhost_installations e JOIN selfhost_installations i ON i.server_id=e.server_id AND i.capability='relay' AND i.state='active' JOIN control_tunnel_nodes r ON r.id=i.node_id
 WHERE e.node_id=u.id AND e.state='active' AND r.roles @> ARRAY['relay']::text[] AND r.ready AND r.state='ready' AND r.last_heartbeat_at>$2::timestamptz-interval '30 seconds'
 AND r.endpoint_host IS NOT NULL AND r.endpoint_tcp_port IS NOT NULL AND paperboat.relay_workspace_eligible_v1(r.id,$1,$4) LIMIT 1) r ON true
WHERE u.held OR u.id IN (SELECT id FROM others)
ORDER BY u.held DESC,u.id LIMIT $3`, accountID, now, runtimewire.MaximumEdgeCandidates, teamID, machineID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]runtimewire.EdgeCandidate, 0, runtimewire.MaximumEdgeCandidates)
	for rows.Next() {
		var item runtimewire.EdgeCandidate
		var host string
		var port int32
		if err := rows.Scan(&item.NodeID, &item.ProcessEpoch, &item.Region, &item.FailureDomain, &host, &port, &item.MeasureOnly, &item.RelayNodeID); err != nil {
			rows.Close()
			if rowErr := rows.Err(); rowErr != nil {
				return nil, errors.Join(err, rowErr)
			}
			return nil, err
		}
		if connectorprotocol.ValidateIdentifier(item.NodeID) != nil || connectorprotocol.ValidateOpaqueEpoch(item.ProcessEpoch) != nil || port < 1 || port > 65535 {
			continue
		}
		item.ProbeAddress = net.JoinHostPort(host, fmt.Sprint(port))
		result = append(result, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// Refresh is how stale an unchanged placement may get before an attachment rewrites it: attachment honors a
// placement observed in the last 2 minutes (runtimeattachment), and every attachment repeats the preference.
const Refresh = time.Minute

// Save accepts only a pair from the current server-issued candidate set. A
// stale report is ignored so a network change cannot strand the machine.
func Save(ctx context.Context, tx *db.Tx, accountID, machineID string, installationGeneration, workerGeneration uint64, preference runtimewire.EdgePreference, candidates []runtimewire.EdgeCandidate, now time.Time) (bool, error) {
	if ctx == nil || tx == nil || connectorprotocol.ValidateIdentifier(accountID) != nil || connectorprotocol.ValidateIdentifier(machineID) != nil || installationGeneration == 0 || workerGeneration == 0 || now.IsZero() {
		return false, ErrInvalid
	}
	lookup := make(map[string]runtimewire.EdgeCandidate, len(candidates))
	for _, candidate := range candidates {
		if candidate.MeasureOnly {
			continue
		}
		lookup[candidate.NodeID+"\x00"+candidate.ProcessEpoch] = candidate
	}
	primary, ok := lookup[preference.PrimaryNodeID+"\x00"+preference.PrimaryProcessEpoch]
	if !ok {
		return false, nil
	}
	if preference.SecondaryNodeID != "" || preference.SecondaryProcessEpoch != "" {
		secondary, exists := lookup[preference.SecondaryNodeID+"\x00"+preference.SecondaryProcessEpoch]
		if !exists || secondary.NodeID == primary.NodeID || primary.FailureDomain == "" || secondary.FailureDomain == "" || primary.FailureDomain == secondary.FailureDomain {
			return false, nil
		}
	}
	_, err := tx.Exec(ctx, `INSERT INTO machine_edge_placements(machine_id,account_id,installation_generation,worker_generation,primary_node_id,primary_process_epoch,secondary_node_id,secondary_process_epoch,observed_at)
VALUES($1,$2,$3,$4,$5,$6,nullif($7,''),nullif($8,''),$9)
ON CONFLICT(machine_id) DO UPDATE SET account_id=EXCLUDED.account_id,installation_generation=EXCLUDED.installation_generation,worker_generation=EXCLUDED.worker_generation,primary_node_id=EXCLUDED.primary_node_id,primary_process_epoch=EXCLUDED.primary_process_epoch,secondary_node_id=EXCLUDED.secondary_node_id,secondary_process_epoch=EXCLUDED.secondary_process_epoch,observed_at=EXCLUDED.observed_at
WHERE (machine_edge_placements.account_id,machine_edge_placements.installation_generation,machine_edge_placements.worker_generation,machine_edge_placements.primary_node_id,machine_edge_placements.primary_process_epoch,machine_edge_placements.secondary_node_id,machine_edge_placements.secondary_process_epoch)
 IS DISTINCT FROM (EXCLUDED.account_id,EXCLUDED.installation_generation,EXCLUDED.worker_generation,EXCLUDED.primary_node_id,EXCLUDED.primary_process_epoch,EXCLUDED.secondary_node_id,EXCLUDED.secondary_process_epoch)
 OR machine_edge_placements.observed_at<$10`, machineID, accountID, installationGeneration, workerGeneration, preference.PrimaryNodeID, preference.PrimaryProcessEpoch, preference.SecondaryNodeID, preference.SecondaryProcessEpoch, now, now.Add(-Refresh))
	return err == nil, err
}
