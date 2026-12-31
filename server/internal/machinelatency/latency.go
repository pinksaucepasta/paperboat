// Package machinelatency stores the connect time each machine measured to the edges and relays it
// can use. The console and CLI show them, and the edgeset package ranks the edges for a workspace's
// default pair by the best fresh edge RTT across its machines. They never pick a path per connection,
// never override a pair chosen in the console, and never confer access. A machine's edge numbers
// arrive on its runtime attachment (the server accepts them only for candidates it issued); its relay
// numbers arrive from its signed-in daemon.
package machinelatency

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

// MaxItems bounds one report and one listing.
const MaxItems = 64

// Fresh is how long a measurement is shown; an older one is stale and hidden.
const Fresh = time.Hour

// Refresh is how old a stored sample may get before a similar one (within 5 ms or 20 %) replaces it.
const Refresh = 10 * time.Minute

var ErrInvalid = errors.New("invalid machine latency report")

// Item is the best measurement a machine has to one region and role: its edges (or relays) in that region, the nearest
// of them. Users see regions only, so no node id appears; Name is Paperboat's display name for a managed region and the
// region id for a customer's own (SelfHosted).
type Item struct {
	Region     string `json:"region"`
	Name       string `json:"name"`
	Role       string `json:"role"`
	RTTMillis  *int   `json:"rtt_ms,omitempty"`      // absent only on a Connected relay region without a fresh time
	SelfHosted bool   `json:"self_hosted,omitempty"` // run by a customer; Paperboat's own pbh nodes have global scope and are not
	// Placement is "primary" or "backup" for the edge region the machine's stored placement uses, empty for the rest.
	Placement string `json:"placement,omitempty"`
	// Connected marks the relay region whose relay an online machine is homed on now.
	Connected bool `json:"connected,omitempty"`
}

// RelaySample is one relay measurement reported by a machine's daemon.
type RelaySample struct {
	NodeID    string `json:"node_id"`
	RTTMillis int64  `json:"rtt_ms"`
}

func validRTT(value int64) bool { return value >= 0 && value <= runtimewire.MaximumLatencyMilliseconds }

// SaveEdgesTx records the edge measurements of one runtime attachment. Only a candidate the server
// issued in this same request is accepted; anything else is ignored rather than failing the attachment.
func SaveEdgesTx(ctx context.Context, tx *db.Tx, machineID string, samples []runtimewire.EdgeLatency, candidates []runtimewire.EdgeCandidate, now time.Time) error {
	if len(samples) > runtimewire.MaximumEdgeCandidates {
		return ErrInvalid
	}
	issued := make(map[string]bool, len(candidates))
	for _, candidate := range candidates {
		issued[candidate.NodeID+"\x00"+candidate.ProcessEpoch] = true
	}
	for _, sample := range samples {
		if !issued[sample.NodeID+"\x00"+sample.ProcessEpoch] || !validRTT(sample.RTTMilliseconds) {
			continue
		}
		// Every attachment repeats its samples; a similar one is kept until it is Refresh old.
		if _, err := tx.Exec(ctx, `INSERT INTO machine_node_latency(machine_id,node_id,role,rtt_ms,measured_at) VALUES($1,$2,'edge',$3,$4)
ON CONFLICT(machine_id,node_id) DO UPDATE SET role='edge',rtt_ms=EXCLUDED.rtt_ms,measured_at=EXCLUDED.measured_at
WHERE machine_node_latency.role<>'edge' OR machine_node_latency.measured_at<$5
 OR (abs(machine_node_latency.rtt_ms-EXCLUDED.rtt_ms)>=5 AND abs(machine_node_latency.rtt_ms-EXCLUDED.rtt_ms)*5>=greatest(machine_node_latency.rtt_ms,1))`, machineID, sample.NodeID, sample.RTTMilliseconds, now, now.Add(-Refresh)); err != nil {
			return err
		}
	}
	return nil
}

// SaveRelays records a daemon's relay measurements. Each node must be a relay the account may use. An empty list (not
// a missing one) says that no relay answers the machine: its relay times go, and RelaysSilentSince says since when.
func SaveRelays(ctx context.Context, database *sql.DB, accountID, machineID string, samples []RelaySample, now time.Time) error {
	if samples == nil || len(samples) > MaxItems {
		return ErrInvalid
	}
	seen := make(map[string]bool, len(samples))
	for _, sample := range samples {
		if sample.NodeID == "" || len(sample.NodeID) > 128 || seen[sample.NodeID] || !validRTT(sample.RTTMillis) {
			return ErrInvalid
		}
		seen[sample.NodeID] = true
	}
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if len(samples) == 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM machine_node_latency WHERE machine_id=$1 AND role='relay'`, machineID); err != nil {
			return err
		}
		// A silence last reported longer than Fresh ago is over (the machine was off): this one starts now.
		if _, err := tx.ExecContext(ctx, `INSERT INTO machine_relay_silence(machine_id,since,reported_at) VALUES($1,$2,$2)
ON CONFLICT(machine_id) DO UPDATE SET reported_at=EXCLUDED.reported_at,
 since=CASE WHEN machine_relay_silence.reported_at>$3 THEN machine_relay_silence.since ELSE EXCLUDED.since END`, machineID, now, now.Add(-Fresh)); err != nil {
			return err
		}
		return tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM machine_relay_silence WHERE machine_id=$1`, machineID); err != nil {
		return err
	}
	for _, sample := range samples {
		result, err := tx.ExecContext(ctx, `INSERT INTO machine_node_latency(machine_id,node_id,role,rtt_ms,measured_at)
SELECT $1,n.id,'relay',$4,$5 FROM control_tunnel_nodes n
WHERE n.id=$2 AND n.roles @> ARRAY['relay']::text[] AND (n.allowed_account_ids IS NULL OR $3=ANY(n.allowed_account_ids))
ON CONFLICT(machine_id,node_id) DO UPDATE SET role='relay',rtt_ms=EXCLUDED.rtt_ms,measured_at=EXCLUDED.measured_at`, machineID, sample.NodeID, accountID, sample.RTTMillis, now)
		if err != nil {
			return err
		}
		if rows, _ := result.RowsAffected(); rows == 0 {
			return ErrInvalid
		}
	}
	return tx.Commit()
}

// List returns a machine's fresh measurements as the best RTT per (region, role), edges first, fastest first inside
// each role. An own node is in the region its workspace has it in (paperboat.node_region_v1). The region of the machine's
// home relay is listed while the machine is online, with or without a fresh time.
func List(ctx context.Context, database *sql.DB, machineID string, now time.Time) ([]Item, error) {
	rows, err := database.QueryContext(ctx, `SELECT x.region,
  CASE WHEN bool_or(EXISTS(SELECT 1 FROM selfhost_installations i WHERE i.node_id=n.id AND i.scope_kind<>'global')) THEN x.region ELSE coalesce(max(r.display_name),x.region) END,
  l.role,min(l.rtt_ms),bool_or(EXISTS(SELECT 1 FROM selfhost_installations i WHERE i.node_id=n.id AND i.scope_kind<>'global')),
  CASE WHEN l.role<>'edge' THEN ''
   WHEN x.region=(SELECT paperboat.node_region_v1(p.primary_node_id,w.kind,w.id) FROM machine_edge_placements p WHERE p.machine_id=$1) THEN 'primary'
   WHEN x.region=(SELECT paperboat.node_region_v1(p.secondary_node_id,w.kind,w.id) FROM machine_edge_placements p WHERE p.machine_id=$1) THEN 'backup'
   ELSE '' END,bool_or(l.connected)
FROM (SELECT node_id,role,rtt_ms,false AS connected FROM machine_node_latency
  WHERE machine_id=$1 AND measured_at>$2::timestamptz-make_interval(secs=>$3::float8)
 UNION ALL SELECT p.home_relay,'relay',NULL,true FROM peer_network_identities p
  JOIN user_machines o ON o.id=p.endpoint_id AND o.user_id=p.user_id AND o.online
  WHERE p.endpoint_id=$1 AND p.role='machine' AND p.revoked_at IS NULL AND p.home_relay IS NOT NULL) l
JOIN user_machines m ON m.id=$1 JOIN control_tunnel_nodes n ON n.id=l.node_id
CROSS JOIN LATERAL (SELECT CASE WHEN l.role='edge' AND m.owner_team_id IS NOT NULL THEN 'team' ELSE 'account' END AS kind,
 CASE WHEN l.role='edge' THEN coalesce(m.owner_team_id,m.user_id) ELSE m.user_id END AS id) w -- edges are the workspace's, relays the account's
-- A team's machine measures the team's relays, which its enroller may not see any more.
CROSS JOIN LATERAL (SELECT coalesce(paperboat.node_region_v1(n.id,w.kind,w.id),CASE WHEN m.owner_team_id IS NOT NULL THEN paperboat.node_region_v1(n.id,'team',m.owner_team_id) END) AS region) x
LEFT JOIN operator_regions r ON r.id=x.region
WHERE x.region IS NOT NULL
GROUP BY x.region,l.role,w.kind,w.id ORDER BY l.role,min(l.rtt_ms),x.region LIMIT $4`, machineID, now, Fresh.Seconds(), MaxItems)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Item{}
	for rows.Next() {
		var item Item
		if err := rows.Scan(&item.Region, &item.Name, &item.Role, &item.RTTMillis, &item.SelfHosted, &item.Placement, &item.Connected); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

// RelaysSilentSince is since when no relay has answered the machine, as it reported within Fresh; zero: it did not.
func RelaysSilentSince(ctx context.Context, database *sql.DB, machineID string, now time.Time) (time.Time, error) {
	var since time.Time
	err := database.QueryRowContext(ctx, `SELECT since FROM machine_relay_silence WHERE machine_id=$1 AND reported_at>$2`, machineID, now.Add(-Fresh)).Scan(&since)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	return since.UTC(), err
}

// Why a machine has no relay times (RelaysMissing).
const (
	RelaysOffline   = "offline"    // the machine is offline
	RelaysNone      = "no_relay"   // its workspace has no relay that is ready
	RelaysSignedOut = "signed_out" // nobody who manages it is signed in on it, and their daemon is what reports
	RelaysPending   = "pending"    // it can report and has not in the last hour
)

// RelaysMissing is why a machine without fresh relay times has none.
func RelaysMissing(ctx context.Context, database *sql.DB, machineID string) (reason string, err error) {
	err = database.QueryRowContext(ctx, `SELECT CASE WHEN NOT m.online THEN $2
 WHEN NOT EXISTS(SELECT 1 FROM control_tunnel_nodes n WHERE n.roles @> ARRAY['relay']::text[] AND n.state='ready' AND n.ready
  AND relay_workspace_eligible_v1(n.id,m.user_id,m.owner_team_id)) THEN $3
 WHEN NOT EXISTS(SELECT 1 FROM cli_client_sessions s WHERE s.user_machine_id=m.id AND s.state='active' AND s.revoked_at IS NULL) THEN $4
 ELSE $5 END FROM user_machines m WHERE m.id=$1`, machineID, RelaysOffline, RelaysNone, RelaysSignedOut, RelaysPending).Scan(&reason)
	return reason, err
}

// Service is the HTTP-facing owner of machine latency.
type Service struct {
	DB  *sql.DB
	Now func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// SaveRelays records relay measurements for a machine the caller has already been authorized for.
func (s *Service) SaveRelays(ctx context.Context, accountID, machineID string, samples []RelaySample) error {
	return SaveRelays(ctx, s.DB, accountID, machineID, samples, s.now())
}

// List returns the machine's fresh measurements.
func (s *Service) List(ctx context.Context, machineID string) ([]Item, error) {
	return List(ctx, s.DB, machineID, s.now())
}

// Best is the lowest RTT any of an account's machines measured to one node within Fresh, and when.
type Best struct {
	RTTMillis  int
	MeasuredAt time.Time
}

// BestForAccount returns Best for each of nodeIDs (a page of at most 100) that one of the account's
// machines measured in the last Fresh; nodes without a fresh sample are absent. One bounded query.
func BestForAccount(ctx context.Context, database *sql.DB, accountID string, nodeIDs []string, now time.Time) (map[string]Best, error) {
	out := map[string]Best{}
	if len(nodeIDs) == 0 {
		return out, nil
	}
	rows, err := database.QueryContext(ctx, `SELECT DISTINCT ON (l.node_id) l.node_id,l.rtt_ms,l.measured_at
FROM machine_node_latency l JOIN user_machines m ON m.id=l.machine_id
WHERE m.user_id=$1 AND m.deleted_at IS NULL AND m.revoked_at IS NULL AND l.node_id=ANY($2::text[])
 AND l.measured_at>$3::timestamptz-make_interval(secs=>$4::float8)
ORDER BY l.node_id,l.rtt_ms,l.measured_at DESC`, accountID, nodeIDs, now, Fresh.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var best Best
		if err := rows.Scan(&id, &best.RTTMillis, &best.MeasuredAt); err != nil {
			return nil, err
		}
		best.MeasuredAt = best.MeasuredAt.UTC()
		out[id] = best
	}
	return out, rows.Err()
}

// RelaysSilentSince returns since when no relay has answered the machine.
func (s *Service) RelaysSilentSince(ctx context.Context, machineID string) (time.Time, error) {
	return RelaysSilentSince(ctx, s.DB, machineID, s.now())
}

// RelaysMissing returns why the machine has no fresh relay times.
func (s *Service) RelaysMissing(ctx context.Context, machineID string) (string, error) {
	return RelaysMissing(ctx, s.DB, machineID)
}
