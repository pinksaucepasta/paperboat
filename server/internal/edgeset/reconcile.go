package edgeset

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Scope names a workspace: a personal account or a team. Account is any member that can stand for
// the workspace when asking which edges it may use (the owner).
type Scope struct {
	Kind    string
	ID      string
	Account string
}

func (s Scope) team() sql.NullString {
	return sql.NullString{String: s.ID, Valid: s.Kind == "team"}
}

// usableEdge is the part of "an edge that may serve a workspace right now" that does not depend on the workspace; now
// is the SQL placeholder holding the observation time. The workspace's own eligibility is added by the caller.
func usableEdge(now string) string {
	return `n.ready AND n.state='ready' AND n.roles @> ARRAY['edge']::text[]
AND n.transports @> ARRAY['http2','http3']::text[]
AND n.last_heartbeat_at>` + now + `::timestamptz-interval '15 seconds' AND n.registry_expires_at>` + now + `
AND (n.drain_deadline IS NULL OR n.drain_deadline>` + now + `)
AND n.carrier_endpoint_host IS NOT NULL AND n.carrier_endpoint_tcp_port IS NOT NULL AND n.carrier_endpoint_quic_port IS NOT NULL
AND n.carrier_server_spki_sha256 IS NOT NULL AND n.carrier_server_certificate_chain_pem IS NOT NULL
AND n.public_ingress_verified_at IS NOT NULL`
}

// scopeRegion is the region node n is in for the workspace whose account is $2 and team $3.
const scopeRegion = `paperboat.node_region_v1(n.id,CASE WHEN $3::text IS NULL THEN 'account' ELSE 'team' END,coalesce($3::text,$2))`

// usableRegionsSQL lists the regions in which some edge can serve the workspace right now.
var usableRegionsSQL = `SELECT DISTINCT ` + scopeRegion + ` FROM control_tunnel_nodes n
WHERE ` + usableEdge("$1") + `
AND paperboat.node_workspace_edge_candidate(n.id,$2,$3)
ORDER BY 1`

// retainsRegion is the test that a node keeps its region in a workspace's pair, now being the SQL placeholder holding the
// observation time and window the one holding how long a silent node is waited for: an edge seen within the window that
// is not draining, or is draining with its drain_deadline still ahead (its existing connections are finishing: a plain
// Drain waits DrainGrace, a Drain and move MoveGrace). A region whose nodes are all drained past their deadline is
// therefore replaced at the next sweep, not after ReplaceAfter of silence (a draining edge still heartbeats).
func retainsRegion(now, window string) string {
	return `n.roles @> ARRAY['edge']::text[] AND n.last_heartbeat_at>` + now + `::timestamptz-` + window + `::interval
AND (n.state<>'draining' OR n.drain_deadline>` + now + `)`
}

// retainedRegionsSQL lists the regions with an eligible edge that retainsRegion (window $4): a region keeps its place in a
// workspace's pair while any of its nodes does.
var retainedRegionsSQL = `SELECT DISTINCT ` + scopeRegion + ` FROM control_tunnel_nodes n
WHERE ` + retainsRegion("$1", "$4") + `
AND paperboat.node_workspace_edge_candidate(n.id,$2,$3)`

// ReconcileScope makes the workspace's stored pair of regions current: a pair keeps its regions while one of
// their nodes stays eligible and recently seen, a gone region is replaced, and a change of mode (managed pool
// versus the workspace's own servers) starts over. It returns whether the stored pair changed. rtt is the
// latency ranking from ReadLatency, read before the transaction: its SIREAD locks over every machine's
// samples would otherwise exhaust Postgres's predicate-lock memory and fail writes to those machines
// (a revoke). The ranking is advisory, so a stale or empty one only changes which edges fill free places.
func ReconcileScope(ctx context.Context, tx *db.Tx, scope Scope, rtt map[string]int, now time.Time) (bool, error) {
	return reconcileScope(ctx, tx, scope, rtt, now, "", false)
}

// PlaceMeasured chooses the workspace's pair again from its machines' first measurements: until then nothing was known, so the pair they
// find is a guess that has no claim to stay. A pair a person picked is kept.
func PlaceMeasured(ctx context.Context, tx *db.Tx, scope Scope, rtt map[string]int, now time.Time) (bool, error) {
	return reconcileScope(ctx, tx, scope, rtt, now, "", true)
}

// reconcileScope is ReconcileScope treating region drop (if not empty) as gone: neither retained nor usable. afresh: PlaceMeasured.
func reconcileScope(ctx context.Context, tx *db.Tx, scope Scope, rtt map[string]int, now time.Time, drop string, afresh bool) (bool, error) {
	if scope.ID == "" || scope.Account == "" || (scope.Kind != "account" && scope.Kind != "team") {
		return false, errors.New("edge set scope is invalid")
	}
	var mode string
	if err := tx.QueryRow(ctx, `SELECT paperboat.workspace_edge_mode($1,$2)`, scope.Account, scope.team()).Scan(&mode); err != nil {
		return false, fmt.Errorf("read workspace edge mode: %w", err)
	}
	var currentMode string
	var current []string
	var generation int64
	var chosen bool
	err := tx.QueryRow(ctx, `SELECT mode,regions,generation,chosen FROM workspace_edge_sets WHERE scope_kind=$1 AND scope_id=$2 FOR UPDATE`, scope.Kind, scope.ID).Scan(&currentMode, &current, &generation, &chosen)
	exists := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("read workspace edge set: %w", err)
	}
	if exists && currentMode != mode {
		current = nil
	}
	usable, err := readRegions(ctx, tx, usableRegionsSQL, now, scope)
	if err != nil {
		return false, err
	}
	retained := map[string]bool{}
	rows, err := tx.Query(ctx, retainedRegionsSQL, now, scope.Account, scope.team(), fmt.Sprintf("%d seconds", int(ReplaceAfter.Seconds())))
	if err != nil {
		return false, fmt.Errorf("read retained regions: %w", err)
	}
	for rows.Next() {
		var region string
		if err = rows.Scan(&region); err != nil {
			break
		}
		retained[region] = true
	}
	rows.Close()
	if err == nil {
		err = rows.Err()
	}
	if err != nil {
		return false, fmt.Errorf("read retained regions: %w", err)
	}
	if drop != "" {
		delete(retained, drop)
		usable = slices.DeleteFunc(usable, func(r string) bool { return r == drop })
	}
	keep := current
	if exists && currentMode == mode && !chosen {
		if keep = Rebalance(current, rtt, usable, Size); afresh && len(rtt) > 0 {
			keep = nil
		}
	}
	size := Size
	if chosen && currentMode == mode && mode == "self-hosted-only" && len(current) > 0 {
		size = min(Size, len(current)) // a person who picked one own region has one; the other servers are there for something else
	}
	pair := choose(scope.Kind+"/"+scope.ID, keep, retained, rtt, usable, size)
	if !chosen || currentMode != mode {
		pair = nearestFirst(pair, rtt)
	}
	if len(pair) == 0 {
		// No edge can serve the workspace right now; keep whatever it had.
		return false, nil
	}
	if exists && currentMode == mode && equal(current, pair) {
		return false, nil
	}
	if err = Store(ctx, tx, scope, mode, pair, now); err != nil {
		return false, err
	}
	return true, nil
}

// latencySQL is the median, over the workspace's live machines with a sample within LatencyFresh, of
// each machine's best RTT to any edge or relay of each region (one stored sample per machine and node), so one outlier
// machine cannot decide placement. A machine measures an edge of every region it may use (edgeplacement.Candidates), so the regions
// outside its pair are measured too. Only nodes of the workspace's kind count: an own region may have the name of one of
// Paperboat's, whose relays the machine measures as well. An even count takes the lower middle value.
const latencySQL = `SELECT region,percentile_disc(0.5) WITHIN GROUP (ORDER BY best) FROM (
 SELECT x.region,l.machine_id,min(l.rtt_ms) AS best FROM ` + measuredFrom + `
 CROSS JOIN LATERAL (SELECT paperboat.node_region_v1(l.node_id,$1,$2) AS region) x
 WHERE x.region IS NOT NULL AND ` + measuredBy + `
  AND l.measured_at>$3::timestamptz-make_interval(secs=>$4::float8)
 GROUP BY x.region,l.machine_id) per_machine
GROUP BY region`

// measuredFrom and measuredBy are the samples of the live machines of the workspace of kind $1 and id $2, to nodes of the kind it uses.
const (
	measuredFrom = `machine_node_latency l JOIN user_machines m ON m.id=l.machine_id`
	measuredBy   = `m.deleted_at IS NULL AND m.revoked_at IS NULL
  AND CASE WHEN $1='team' THEN m.owner_team_id=$2 ELSE m.user_id=$2 AND m.owner_team_id IS NULL END
  AND EXISTS(SELECT 1 FROM selfhost_installations i WHERE i.node_id=l.node_id AND i.scope_kind<>'global')
   =EXISTS(SELECT 1 FROM selfhost_pool_policies p WHERE p.capability='tunnel' AND p.scope_kind=$1 AND p.scope_id=$2 AND p.mode='self-hosted-only')`
)

// Measured reports whether a machine of the workspace has ever measured an edge of the kind it uses.
func Measured(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, scope Scope) (measured bool, err error) {
	err = q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM `+measuredFrom+` WHERE l.role='edge' AND `+measuredBy+`)`, scope.Kind, scope.ID).Scan(&measured)
	return measured, err
}

// ReadLatency reads the ranking outside the reconcile transaction (a plain read on the pool or any
// read-committed handle), never inside the serializable one.
func ReadLatency(ctx context.Context, q interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, scope Scope, now time.Time) (map[string]int, error) {
	rows, err := q.Query(ctx, latencySQL, scope.Kind, scope.ID, now, LatencyFresh.Seconds())
	if err != nil {
		return nil, fmt.Errorf("read edge latency: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var region string
		var rtt int
		if err := rows.Scan(&region, &rtt); err != nil {
			return nil, fmt.Errorf("read edge latency: %w", err)
		}
		out[region] = rtt
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read edge latency: %w", err)
	}
	return out, nil
}

// Store writes the workspace's pair of regions, in order (the first is the primary, the second the backup): a
// new row, or the next generation of the existing one. It queues the wake of the workspace's machines (EnqueueWake) in
// the same transaction; the caller drains it after commit (DrainWakes), and the sweep drains whatever a crash left.
func Store(ctx context.Context, tx *db.Tx, scope Scope, mode string, regions []string, now time.Time) error {
	if _, err := tx.Exec(ctx, `INSERT INTO workspace_edge_sets(scope_kind,scope_id,mode,regions,assigned_at) VALUES($1,$2,$3,$4,$5)
ON CONFLICT (scope_kind,scope_id) DO UPDATE SET mode=excluded.mode,regions=excluded.regions,generation=workspace_edge_sets.generation+1,assigned_at=excluded.assigned_at,
 chosen=workspace_edge_sets.chosen AND workspace_edge_sets.mode=excluded.mode`, scope.Kind, scope.ID, mode, regions, now); err != nil {
		return fmt.Errorf("store workspace edge pair: %w", err)
	}
	return EnqueueWake(ctx, tx, scope)
}

// MarkChosen records whether a person chose the stored pair (selfhost.SetEdgePair): the system then only
// replaces a region that is gone and never re-ranks it by latency (Rebalance). A change of mode clears it again.
func MarkChosen(ctx context.Context, tx *db.Tx, scope Scope, chosen bool) error {
	if _, err := tx.Exec(ctx, `UPDATE workspace_edge_sets SET chosen=$3 WHERE scope_kind=$1 AND scope_id=$2`, scope.Kind, scope.ID, chosen); err != nil {
		return fmt.Errorf("mark workspace edge pair chosen: %w", err)
	}
	return nil
}

// NodeStatusSQL is the status an edge node shows account-visible inventories: ready only on a fresh
// heartbeat with a complete carrier endpoint, as an observation and not a promise of admission. now is
// the SQL placeholder holding the observation time; the node's alias is n.
func NodeStatusSQL(now string) string {
	return `CASE WHEN n.state='draining' OR n.drain_deadline IS NOT NULL THEN 'draining'
 WHEN n.state='ready' AND n.ready=true AND n.last_heartbeat_at>` + now + `::timestamptz-interval '15 seconds'
 AND n.registry_expires_at>` + now + `::timestamptz AND n.transports @> ARRAY['http3','http2']::text[]
 AND n.carrier_endpoint_host IS NOT NULL AND n.carrier_endpoint_tcp_port IS NOT NULL AND n.carrier_endpoint_quic_port IS NOT NULL
 AND n.carrier_server_spki_sha256 IS NOT NULL AND n.carrier_server_certificate_chain_pem IS NOT NULL
 THEN 'ready' ELSE 'unavailable' END`
}

func readRegions(ctx context.Context, tx *db.Tx, query string, now time.Time, scope Scope) ([]string, error) {
	rows, err := tx.Query(ctx, query, now, scope.Account, scope.team())
	if err != nil {
		return nil, fmt.Errorf("read usable regions: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var region string
		if err := rows.Scan(&region); err != nil {
			return nil, fmt.Errorf("read usable regions: %w", err)
		}
		out = append(out, region)
	}
	return out, rows.Err()
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// scopesSQL lists, after ($1,$2), the workspaces whose stored pair ReconcileScope would change: no pair yet or a mode
// that moved (and an edge that can serve it exists: with none, ReconcileScope keeps whatever it had), a region with no
// node retained (silent past $6, or all drained past their deadline: retainsRegion), more regions than Size, or a free place with a usable edge in another region to fill it.
// Every other workspace keeps its pair (choose keeps retained regions), so it costs nothing: walking every workspace
// each second was ~7 queries per workspace and grew with accounts, not machines.
//
// A pair nobody chose is ranked again (Rebalance, nearestFirst) once its machines measured another region than its first after the
// assignment; machines repeat samples every machinelatency.Refresh, so a quiet workspace costs one cheap pass. The quick form does that only
// for a pair of the last 10 minutes: a new workspace's first pair was chosen before anything was measured.
//
// full adds the per-workspace eligibility of nodes (node_workspace_edge_candidate, ~1 ms per call and node): a region that stopped being
// eligible without going silent is found by the next full pass. Mode is read from the pool policy row, not through workspace_edge_mode.
func scopesSQL(full bool) string {
	// node is the test that one of the workspace's nodes meets test. This is the one place where the two kinds of workspace differ, because
	// their nodes never mix: its own are the ones in its pool, each in the region the workspace has it in.
	node := func(test func(region string) string) string {
		eligible := ""
		if full {
			eligible = " AND paperboat.node_workspace_edge_candidate(n.id,s.account,s.team)"
		}
		return `CASE WHEN coalesce(pool.mode,'managed-only')='self-hosted-only' THEN EXISTS (
  SELECT 1 FROM selfhost_installations i JOIN control_tunnel_nodes n ON n.id=i.node_id
  WHERE i.id=ANY(pool.installation_ids) AND ` + test("paperboat.node_region_v1(n.id,s.kind,s.id)") + eligible + `)
 ELSE EXISTS (SELECT 1 FROM control_tunnel_nodes n WHERE ` + test("n.region") + eligible + `) END`
	}
	fresh := " AND e.assigned_at>$5::timestamptz-interval '10 minutes'"
	if full {
		fresh = ""
	}
	rebalance := `
 OR (NOT e.chosen` + fresh + ` AND EXISTS (SELECT 1 FROM machine_node_latency l
  JOIN user_machines m ON m.id=l.machine_id AND m.deleted_at IS NULL AND m.revoked_at IS NULL
  WHERE l.measured_at>e.assigned_at AND paperboat.node_region_v1(l.node_id,s.kind,s.id)<>e.regions[1]
   AND CASE WHEN s.kind='team' THEN m.owner_team_id=s.id ELSE m.user_id=s.id AND m.owner_team_id IS NULL END))`
	return `SELECT s.kind,s.id,s.account FROM (
 SELECT 'account'::text AS kind,m.user_id AS id,m.user_id AS account,NULL::text AS team FROM user_machines m JOIN users u ON u.id=m.user_id AND u.status='active'
  WHERE m.owner_team_id IS NULL AND m.deleted_at IS NULL AND m.revoked_at IS NULL GROUP BY m.user_id
 UNION ALL SELECT 'team',t.team_id,t.owner_account,t.team_id FROM teams t WHERE t.deleted_at IS NULL AND NOT t.suspended
) s LEFT JOIN workspace_edge_sets e ON e.scope_kind=s.kind AND e.scope_id=s.id
LEFT JOIN selfhost_pool_policies pool ON pool.capability='tunnel' AND pool.scope_kind=s.kind AND pool.scope_id=s.id
WHERE (s.kind,s.id)>($1,$2) AND (
 ((e.scope_id IS NULL OR e.mode IS DISTINCT FROM coalesce(pool.mode,'managed-only')) AND ` + node(func(string) string { return usableEdge("$5") }) + `)
 OR cardinality(e.regions)>$4
 OR EXISTS (SELECT 1 FROM unnest(e.regions) AS member(region) WHERE NOT ` + node(func(region string) string {
		return region + "=member.region AND " + retainsRegion("$5", "$6")
	}) + `)
 OR (cardinality(e.regions)<$4 AND NOT (e.chosen AND e.mode='self-hosted-only') AND ` + node(func(region string) string {
		return usableEdge("$5") + " AND " + region + "<>ALL(e.regions)"
	}) + `)` + rebalance + `)
ORDER BY s.kind,s.id LIMIT $3`
}

var quickScopesSQL, fullScopesSQL = scopesSQL(false), scopesSQL(true)

// SweepEvery is how often the worker looks for workspaces whose set must change. Explicit changes (a self-hosted
// pool edit, a machine's first attachment) reconcile or assign synchronously; the sweep is the safety net for a
// member silent past ReplaceAfter (10 minutes), so seconds are enough.
const SweepEvery = 15 * time.Second

// FullSweepEvery is how many sweeps pass between two full ones (every five minutes at SweepEvery).
const FullSweepEvery = 20

// Sweep reconciles the workspaces whose set would change: with full false only by the quick test (SweepEvery), with
// full true by every test (the worker's every FullSweepEvery-th run, and ReconcileAll).
func Sweep(ctx context.Context, database *db.DB, now time.Time, full bool) (int, error) {
	const page = 100
	query := quickScopesSQL
	if full {
		query = fullScopesSQL
	}
	if err := announceServing(ctx, database); err != nil {
		return 0, err
	}
	// Wakes left by a crash between a pair's commit and its drain go out here, within SweepEvery.
	DrainWakesLogged(ctx, database)
	changed := 0
	kind, id := "", ""
	for {
		var scopes []Scope
		rows, err := database.Pool().Query(ctx, query, kind, id, page, Size, now, fmt.Sprintf("%d seconds", int(ReplaceAfter.Seconds())))
		if err != nil {
			return changed, fmt.Errorf("list workspaces: %w", err)
		}
		for rows.Next() {
			var s Scope
			if err = rows.Scan(&s.Kind, &s.ID, &s.Account); err != nil {
				break
			}
			scopes = append(scopes, s)
		}
		rows.Close()
		if err == nil {
			err = rows.Err()
		}
		if err != nil {
			return changed, fmt.Errorf("list workspaces: %w", err)
		}
		for _, scope := range scopes {
			var did bool
			rtt, err := ReadLatency(ctx, database.Pool(), scope, now)
			if err != nil {
				return changed, fmt.Errorf("reconcile %s %s: %w", scope.Kind, scope.ID, err)
			}
			err = database.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
				var inner error
				did, inner = ReconcileScope(ctx, tx, scope, rtt, now)
				return inner
			})
			if err != nil {
				return changed, fmt.Errorf("reconcile %s %s: %w", scope.Kind, scope.ID, err)
			}
			if did {
				changed++
			}
		}
		DrainWakesLogged(ctx, database)
		if len(scopes) < page {
			return changed, nil
		}
		kind, id = scopes[len(scopes)-1].Kind, scopes[len(scopes)-1].ID
	}
}

// LockWorkspace takes the lock every writer of a workspace's edge policy holds (the pool policy in selfhost
// takes the same key), until the transaction ends.
func LockWorkspace(ctx context.Context, tx *db.Tx, scope Scope) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('browser-edge-policy:'||$1||':'||$2,0))`, scope.Kind, scope.ID)
	return err
}

// EnsureTx gives a workspace its first pair of regions inside the caller's transaction (a machine attaching
// before the periodic reconcile has seen its workspace). An existing set is left to the reconciler. The first
// assignment holds the workspace lock and looks again, so it never overwrites a pair chosen while it waited.
func EnsureTx(ctx context.Context, tx *db.Tx, scope Scope, now time.Time) error {
	present := func() (bool, error) {
		var found bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workspace_edge_sets WHERE scope_kind=$1 AND scope_id=$2)`, scope.Kind, scope.ID).Scan(&found); err != nil {
			return false, fmt.Errorf("read workspace edge set: %w", err)
		}
		return found, nil
	}
	if found, err := present(); err != nil || found {
		return err
	}
	if err := LockWorkspace(ctx, tx, scope); err != nil {
		return fmt.Errorf("lock workspace edge policy: %w", err)
	}
	if found, err := present(); err != nil || found {
		return err
	}
	// The first assignment has no latency samples to rank by (the machine is only attaching).
	_, err := ReconcileScope(ctx, tx, scope, nil, now)
	return err
}
