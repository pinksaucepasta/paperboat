package controlplane

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/accountingauthority"
	wire "github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/safego"

	"github.com/pinksaucepasta/paperboat/server/internal/db"

	"github.com/pinksaucepasta/paperboat/server/internal/ingressprojection"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/shared/relayshare"
)

// HTTP01Source supplies the http-01 responses an edge must serve. ForEdge also
// records that the edge has fetched them, which the issuer waits for.
type HTTP01Source interface {
	ForEdge(nodeID string) []wire.HTTP01Response
}

// handleIngress is mounted only beneath the authenticated edge-control mux.
// A complete empty snapshot revokes authority; failed reads never renew it.
func (s *EdgeService) handleIngress(w http.ResponseWriter, r *http.Request) {
	var input struct {
		NodeID       string `json:"edge_node_id"`
		ProcessEpoch string `json:"process_epoch"`
		// Version is the version of the answer the edge holds; when it is still current only fresh
		// times come back (F21-38).
		Version string `json:"version,omitempty"`
		// Demand is what each throttled workspace asked of this edge, in bytes per second (assignThrottleRates).
		Demand map[string]relayshare.Demand `json:"throttle_demand,omitempty"`
	}
	if !s.decode(w, r, &input) {
		return
	}
	if wire.ValidateIdentifier(input.NodeID) != nil || wire.ValidateOpaqueEpoch(input.ProcessEpoch) != nil {
		writeEdgeError(w, r, http.StatusBadRequest, "invalid_request", false, 0)
		return
	}
	for _, d := range input.Demand {
		if !validRate(d.Offered) || !validRate(d.Held) {
			writeEdgeError(w, r, http.StatusBadRequest, "invalid_request", false, 0)
			return
		}
	}
	// Only a verified public edge is served ingress decisions. A relay, or an edge whose public ingress has not
	// been verified, gets a clear final answer instead of a retryable 5xx it would keep polling.
	if state, err := s.ingressNodeState(r.Context(), input.NodeID); err != nil {
		writeEdgeError(w, r, http.StatusServiceUnavailable, "control_unavailable", true, 1000, err)
		return
	} else if state != ingressNodeVerifiedEdge {
		writeEdgeError(w, r, http.StatusConflict, state, false, 0)
		return
	}
	decisions, throttled, blocked, ipRules, offline, unavailable, err := s.ingressProjection(r.Context(), input.NodeID, input.ProcessEpoch, false, input.Demand)
	if err != nil {
		writeEdgeError(w, r, http.StatusServiceUnavailable, "control_unavailable", true, 1000, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var responses []wire.HTTP01Response
	// The field exists only where http-01 is configured (staging).
	if s.http01 != nil {
		responses = s.http01.ForEdge(input.NodeID)
	}
	entries, err := s.entries(r.Context(), input.NodeID)
	if err != nil {
		writeEdgeError(w, r, http.StatusServiceUnavailable, "control_unavailable", true, 1000, err)
		return
	}
	version := wire.IngressVersion(decisions, throttled, blocked, ipRules, offline, unavailable, responses, entries)
	if input.Version == version {
		expires := make([]time.Time, len(decisions))
		for i, d := range decisions {
			expires[i] = d.ExpiresAt
		}
		writeEdgeSnapshot(w, r, map[string]any{"complete": true, "unchanged": true, "version": version, "issued_at": latestIssuedAt(decisions), "expires_at": expires})
		return
	}
	snapshotBody := map[string]any{"complete": true, "version": version, "decisions": decisions, "throttled": throttled, "blocked": blocked, "ip_rules": ipRules, "offline": offline, "unavailable": unavailable, "entries": entries}
	if s.http01 != nil {
		snapshotBody["http01_responses"] = responses
	}
	writeEdgeSnapshot(w, r, snapshotBody)
}

// entries are the regions of the TCP and UDP tunnels the edge listens for, as edge_entry_v1 names them to it.
func (s *EdgeService) entries(ctx context.Context, nodeID string) (entries []string, err error) {
	err = s.store.Pool().QueryRow(ctx, `SELECT paperboat.node_entries_v1($1)`, nodeID).Scan(&entries)
	return entries, err
}

// ingressProjection is the database work behind one desired-state answer: the node's decisions, the throttles
// and takedowns that withhold some of them, the owners' IP rules and the tunnels whose owner is offline.
func (s *EdgeService) ingressProjection(ctx context.Context, nodeID, epoch string, readOnly bool, demand map[string]relayshare.Demand) (decisions []wire.IngressDecision, throttled []wire.IngressThrottle, blocked []wire.IngressBlock, ipRules []wire.IngressIPRule, offline []wire.IngressOffline, unavailable []wire.IngressUnavailable, err error) {
	quota, _ := s.scopedBandwidth.(accountingauthority.QuotaChecker)
	decisions, err = (ingressprojection.SQLIngressSource{DB: s.store, Quota: quota, Throttled: &throttled, Unavailable: &unavailable, ReadOnly: readOnly}).Edge(ctx, nodeID, epoch)
	if err != nil {
		return nil, nil, nil, nil, nil, nil, err
	}
	if blocked, err = withholdBlocked(ctx, s.store, &decisions, &throttled); err != nil {
		return nil, nil, nil, nil, nil, nil, err
	}
	// A customer-owned edge carries no Paperboat fair-use slowdown and no browser-terminal cap.
	customerOwned, err := s.customerOwnedNode(ctx, nodeID)
	if err != nil {
		return nil, nil, nil, nil, nil, nil, err
	}
	if customerOwned {
		throttled = nil
	} else {
		attached, err := s.attachedTerminals(ctx, nodeID)
		if err != nil {
			return nil, nil, nil, nil, nil, nil, err
		}
		throttled = s.addFileThrottles(ctx, attached, throttled)
		reporting := nodeID
		if readOnly { // nobody asked: no edge reports with it
			reporting = ""
		}
		if err = s.assignThrottleRates(ctx, reporting, demand, throttled); err != nil {
			return nil, nil, nil, nil, nil, nil, err
		}
		throttled = s.addTerminalCaps(attached, throttled)
	}
	if ipRules, err = ownerIPRules(ctx, s.store, decisions); err != nil {
		return nil, nil, nil, nil, nil, nil, err
	}
	offline, err = offlineTunnels(ctx, s.store, nodeID)
	return decisions, throttled, blocked, ipRules, offline, unavailable, err
}

// attachedTerminal is one runtime hostname with a console browser terminal, or another counted channel, attached on this
// edge, the workspace that pays for it and the number of edges that workspace's terminals are attached on.
type attachedTerminal struct {
	workspace, host string
	edges           int64
}

// attachedTerminals lists the console browser terminals and counted channels attached on this edge. Terminals have no ingress decision of their own; the
// attachments (native usage authorities, renewed while attached) say which workspaces and hosts to list.
func (s *EdgeService) attachedTerminals(ctx context.Context, nodeID string) ([]attachedTerminal, error) {
	rows, err := s.store.SQL().QueryContext(ctx, `SELECT n.workspace_id,r.public_host,
 (SELECT count(DISTINCT a.edge_node_id) FROM paperboat.native_usage_authorities a WHERE a.workspace_id=n.workspace_id AND a.resource_kind='terminal' AND coalesce(a.attached_until,a.expires_at)>now())
FROM paperboat.native_usage_authorities n
JOIN paperboat.user_machines m ON m.id=n.machine_id
JOIN paperboat.control_routes r ON r.environment_id=m.environment_id AND r.kind='runtime_https_wss' AND r.applied_node_id=$1
WHERE n.resource_kind IN ('terminal','machine') AND n.edge_node_id=$1 AND coalesce(n.attached_until,n.expires_at)>now()
GROUP BY n.workspace_id,r.public_host`, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []attachedTerminal
	for rows.Next() {
		var t attachedTerminal
		if err := rows.Scan(&t.workspace, &t.host, &t.edges); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// fileThrottleHost is the hostname a terminal's FILE transfers are listed and paced under: apart from the terminal's own entry
// (its anti-abuse cap), so the two buckets never mix.
func fileThrottleHost(host string) string { return "files:" + host }

// addFileThrottles lists, for each workspace past its included traffic that has a terminal or a counted channel attached here, its
// file-transfer key, so the edge paces the files sent and downloaded (see edgehttp.terminalPacing) with the workspace's allowance bucket like its other
// public traffic. The gate is cached and fails open (a slow database never throttles an upload). Typing and terminal output are not
// listed: they are neither counted nor slowed by the allowance.
func (s *EdgeService) addFileThrottles(ctx context.Context, attached []attachedTerminal, throttled []wire.IngressThrottle) []wire.IngressThrottle {
	if s.speeds.Workspace == nil {
		return throttled
	}
	now := s.clock()
	for _, t := range attached {
		if s.speeds.Workspace.Denied(ctx, t.workspace, now) {
			throttled = append(throttled, wire.IngressThrottle{Hostname: fileThrottleHost(t.host), Workspace: t.workspace})
		}
	}
	return throttled
}

// addTerminalCaps lists each attached terminal's runtime hostname with this edge's share of the workspace's terminal cap
// (config.FairUse.TerminalMbit divided by the edges the workspace's terminals are attached on), so all the workspace's typing and output
// together stays under the cap however many sessions or edges carry it. The cap is anti-abuse only; file transfers are not under it.
func (s *EdgeService) addTerminalCaps(attached []attachedTerminal, throttled []wire.IngressThrottle) []wire.IngressThrottle {
	capBytes := int64(s.fairUse.TerminalMbit * bytesPerMbit)
	for _, t := range attached {
		throttled = append(throttled, wire.IngressThrottle{Hostname: t.host, Workspace: t.workspace, BytesPerSecond: max(capBytes/max(t.edges, 1), minThrottleBytesPerSecond), Terminal: true})
	}
	return throttled
}

// minThrottleBytesPerSecond keeps one edge's share of a throttled workspace able to move a request at all.
const minThrottleBytesPerSecond = 1024

// throttleSteps is into how many steps a workspace's slow speed is divided for an edge's share, so that the share, and with it the
// whole answer, does not change with every little change of the traffic.
const throttleSteps = 16

// assignThrottleRates gives each throttle entry node's share of its workspace's slow speed: its plan's rate
// (limits.PlanSet.SlowMbit) divided among the edges that carry the workspace by what each reports is asked of it (demand,
// relayDemandBook), so the busy edge gets nearly all of it and the workspace as a whole stays at the plan's rate. Until every
// edge that carries it has reported, and without a node, each gets an even share.
func (s *EdgeService) assignThrottleRates(ctx context.Context, node string, demand map[string]relayshare.Demand, throttled []wire.IngressThrottle) error {
	type speed struct{ whole, edges int64 }
	speeds, plan := map[string]speed{}, map[string]float64{}
	for _, entry := range throttled {
		workspace := entry.Workspace
		if _, known := speeds[workspace]; known {
			continue
		}
		var paid, team bool
		var edges int64
		if err := s.store.SQL().QueryRowContext(ctx, `SELECT
 coalesce((SELECT w.product_code IS NOT NULL AND billing_workspace_paid_until(w)>now() FROM billing_workspaces w WHERE w.id=$1),false),starts_with($1,'team:'),
 (SELECT count(DISTINCT a.edge_node_id) FROM usage_accounting_authorities a WHERE a.workspace_id=$1 AND a.admission_expires_at>now())`, workspace).Scan(&paid, &team, &edges); err != nil {
			return err
		}
		name := limits.Free
		if paid && team {
			name = limits.Team
		} else if paid {
			name = limits.Pro
		}
		speeds[workspace] = speed{limits.ForPlan(name).SlowBytesPerSecond(), max(edges, 1)}
		plan[workspace] = float64(speeds[workspace].whole) / bytesPerMbit
	}
	var shares map[string]float64
	if node != "" {
		shares = s.edgeDemand.divide(node, demand, plan, s.clock())
	}
	for i := range throttled {
		workspace := throttled[i].Workspace
		of := speeds[workspace]
		rate := of.whole / of.edges
		if of.edges > 1 && s.edgeDemand.reported(workspace) >= of.edges {
			if share, shared := shares[workspace]; shared {
				rate = int64(share * bytesPerMbit)
				if step := max(of.whole/throttleSteps, 1); rate > step {
					rate -= rate % step
				}
			}
		}
		throttled[i].BytesPerSecond = max(rate, minThrottleBytesPerSecond)
	}
	return nil
}

const bytesPerMbit = 125_000

// offlineTunnels lists the hostnames of each active HTTP tunnel whose machine stopped serving it: every
// runtime carrier of the machine ended after it was ready (the machine stopped or its daemon is restarting: seconds,
// not the 90 s before it is swept offline), or the machine is offline. The edge answers with the "machine offline" page on
// every edge instead of 503 tunnel_starting where the route lingers until its admission lapses and 404 elsewhere
// (G-17). A temporary tunnel is one of them until its lease ends, however long its machine sleeps; a machine's own name
// (private access) is not. A tunnel whose machine has a carrier admitted within its 45 s attach window and not ready yet is starting
// (the window of migration 528), and one whose ended carrier's admission lapsed is left to the offline sweep. Prior art: cloudflared's
// 1033 and ngrok's ERR_NGROK_3200 pages for a tunnel whose connector is gone. It grants no authority.
func offlineTunnels(ctx context.Context, store *db.DB, nodeID string) ([]wire.IngressOffline, error) {
	rows, err := store.Pool().Query(ctx, `SELECT DISTINCT publication.hostname FROM tunnels t
LEFT JOIN tunnel_leases l ON l.tunnel_id=t.id
JOIN endpoints e ON e.tunnel_id=t.id AND e.desired_state='active'
JOIN user_machines m ON m.id=e.agent_machine_id
JOIN users owner ON owner.id=t.account_id AND (owner.status='active' OR m.owner_team_id=t.owner_team_id)
JOIN LATERAL (
 SELECT substring(t.stable_endpoint from 9) AS hostname WHERE paperboat.workspace_edge_mode(t.account_id,t.owner_team_id)='managed-only'
 UNION ALL
 SELECT d.hostname FROM tunnel_domains d WHERE d.tunnel_id=t.id
 AND d.deleted_at IS NULL AND EXISTS(SELECT 1 FROM paperboat.workspace_domains wd WHERE wd.id=d.workspace_domain_id AND wd.ownership_state='verified') AND d.conflict_state='clear'
 AND paperboat.tunnel_domain_certificate_serves(d.certificate_state,d.certificate_reference,d.certificate_expires_at)
) publication ON true
WHERE t.desired_state='active' AND t.deleted_at IS NULL AND (t.expires_at IS NULL OR t.expires_at>now())
 AND (l.tunnel_id IS NULL OR (l.end_reason IS NULL AND l.owner_session_kind<>'lazy_runtime'))
 AND t.stable_endpoint LIKE 'https://%'
 AND EXISTS (SELECT 1 FROM tunnel_routes tr WHERE tr.tunnel_id=t.id AND tr.protocol='http' AND tr.desired_state='active')
 AND m.revoked_at IS NULL AND m.deleted_at IS NULL
 AND (NOT (m.state='online' AND m.online)
  OR (EXISTS (SELECT 1 FROM runtime_carrier_attachments a WHERE a.machine_id=m.id AND a.ever_ready AND NOT a.ready AND a.expires_at>now())
   AND NOT EXISTS (SELECT 1 FROM runtime_carrier_attachments a WHERE a.machine_id=m.id
    AND (a.ready OR (NOT a.ever_ready AND a.attached_at>now()-interval '45 seconds')))))
 AND paperboat.node_workspace_edge_eligible($1,t.account_id,t.owner_team_id)
ORDER BY 1`, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	offline := []wire.IngressOffline{}
	for rows.Next() {
		var o wire.IngressOffline
		if err := rows.Scan(&o.Hostname); err != nil {
			return nil, err
		}
		offline = append(offline, o)
	}
	return offline, rows.Err()
}

// Warm answers the desired-state projection internally for the verified edges, parallel times at once, so
// every pooled connection has prepared its statements before the replacement server reports ready. It reads
// only: no accounting binding is retained, so it never takes an edge's accounting lock. A server with no verified edge has nothing to warm.
func (s *EdgeService) Warm(ctx context.Context, parallel int) error {
	rows, err := s.store.SQL().QueryContext(ctx, `SELECT id, process_epoch FROM control_tunnel_nodes WHERE roles @> ARRAY['edge']::text[] AND public_ingress_verified_at IS NOT NULL ORDER BY last_heartbeat_at DESC NULLS LAST LIMIT 3`)
	if err != nil {
		return fmt.Errorf("list edges to warm: %w", err)
	}
	type node struct{ id, epoch string }
	var nodes []node
	for rows.Next() {
		var n node
		if err := rows.Scan(&n.id, &n.epoch); err != nil {
			rows.Close()
			return err
		}
		nodes = append(nodes, n)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	var wg sync.WaitGroup
	failures := make(chan error, len(nodes)*parallel)
	for _, n := range nodes {
		for range parallel {
			wg.Add(1)
			go func() {
				defer safego.Report()
				defer wg.Done()
				if _, _, _, _, _, _, err := s.ingressProjection(ctx, n.id, n.epoch, true, nil); err != nil {
					failures <- err
				}
			}()
		}
	}
	wg.Wait()
	close(failures)
	return <-failures
}

// latestIssuedAt is the newest issue time of the answer; a kept decision never gets a longer window.
func latestIssuedAt(decisions []wire.IngressDecision) (latest time.Time) {
	for _, d := range decisions {
		if d.IssuedAt.After(latest) {
			latest = d.IssuedAt
		}
	}
	return latest
}

const (
	ingressNodeVerifiedEdge = "verified_edge"
	ingressNodeNotEdge      = "node_not_edge"
	ingressNodeNotVerified  = "node_not_verified"
)

// ingressNodeState says whether the node may be served ingress decisions: a node with the edge role whose public
// ingress address has been verified. Unknown nodes are reported as not an edge.
func (s *EdgeService) ingressNodeState(ctx context.Context, nodeID string) (string, error) {
	var isEdge, verified bool
	err := s.store.SQL().QueryRowContext(ctx, `SELECT roles @> ARRAY['edge']::text[], public_ingress_verified_at IS NOT NULL FROM control_tunnel_nodes WHERE id=$1`, nodeID).Scan(&isEdge, &verified)
	if errors.Is(err, sql.ErrNoRows) {
		return ingressNodeNotEdge, nil
	}
	if err != nil {
		return "", err
	}
	switch {
	case !isEdge:
		return ingressNodeNotEdge, nil
	case !verified:
		return ingressNodeNotVerified, nil
	}
	return ingressNodeVerifiedEdge, nil
}

// withholdBlocked removes the decisions and throttles of hostnames an operator took down
// (publication_blocks) and returns those hostnames, so the edge answers the takedown page without
// contacting the origin. A name is listed only when this edge has a decision for it, or for the wildcard over it. The
// hostnames of tunnels owned by a banned account or team are listed whether or not
// this edge holds a decision for them: their machines lost access, so a decision may be gone already,
// and the edge must still answer the takedown page rather than "this address does not exist".
func withholdBlocked(ctx context.Context, store *db.DB, decisions *[]wire.IngressDecision, throttled *[]wire.IngressThrottle) ([]wire.IngressBlock, error) {
	names := make([]string, 0, len(*decisions))
	for _, d := range *decisions {
		names = append(names, d.Binding.Hostname)
	}
	blocked := []wire.IngressBlock{}
	taken := map[string]bool{}
	if len(names) > 0 {
		rows, err := store.Pool().Query(ctx, `SELECT hostname, legal FROM publication_blocks WHERE blocked AND (hostname = ANY($1::text[])
 OR '*.'||substring(hostname from strpos(hostname,'.')+1) = ANY($1::text[]))`, names)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var b wire.IngressBlock
			if err := rows.Scan(&b.Hostname, &b.Legal); err != nil {
				return nil, err
			}
			taken[b.Hostname] = true
			blocked = append(blocked, b)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	// The list covers every banned owner's name, so it also withholds those among this edge's decisions.
	listed, err := bannedOwnerHostnames(ctx, store)
	if err != nil {
		return nil, err
	}
	for _, host := range listed {
		if !taken[host] {
			taken[host] = true
			blocked = append(blocked, wire.IngressBlock{Hostname: host})
		}
	}
	*decisions = slices.DeleteFunc(*decisions, func(d wire.IngressDecision) bool { return taken[d.Binding.Hostname] })
	*throttled = slices.DeleteFunc(*throttled, func(d wire.IngressThrottle) bool { return taken[d.Hostname] })
	return blocked, nil
}

// bannedOwnerHostnamesSQL reads the bans first (two arrays, evaluated once): joined to bans row by row, it compared every
// endpoint ever kept (32,000 on prod) with an empty ban list, 67 ms on each edge pull.
var bannedOwnerHostnamesSQL = `SELECT DISTINCT hostname FROM (
 SELECT r.hostname FROM endpoint_routes r JOIN endpoints e ON e.id=r.endpoint_id AND e.desired_state='active'
  WHERE ` + bannedOwner("e") + `
 UNION ALL
 SELECT substring(t.stable_endpoint from 9) FROM tunnel_leases l JOIN tunnels t ON t.id=l.tunnel_id
  WHERE l.end_reason IS NULL AND ` + bannedOwner("t") + `
 UNION ALL
 SELECT d.hostname FROM tunnel_domains d JOIN tunnels t ON t.id=d.tunnel_id AND t.account_id=d.account_id
  WHERE d.deleted_at IS NULL AND ` + bannedOwner("t") + `

) h WHERE hostname IS NOT NULL ORDER BY hostname`

// bannedOwner is the SQL test that the owner of alias's row, a team or else an account, is under a running ban.
func bannedOwner(alias string) string {
	return `(` + alias + `.owner_team_id IS NULL AND ` + alias + `.account_id = ANY(ARRAY(SELECT subject_id FROM bans WHERE lifted_at IS NULL AND subject_kind='user'))
   OR ` + alias + `.owner_team_id = ANY(ARRAY(SELECT subject_id FROM bans WHERE lifted_at IS NULL AND subject_kind='team')))`
}

// bannedOwnerHostnames lists the hostnames of the tunnels of accounts and teams under a running ban.
func bannedOwnerHostnames(ctx context.Context, store *db.DB) ([]string, error) {
	rows, err := store.Pool().Query(ctx, bannedOwnerHostnamesSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var host string
		if err := rows.Scan(&host); err != nil {
			return nil, err
		}
		out = append(out, host)
	}
	return out, rows.Err()
}

// ownerIPRules lists the owner's IP allow and deny lists (access_ip_rules) for the hostnames of this
// edge's decisions. A decision's Binding.TunnelID is the runtime carrier's identity, not the tunnel's, so the tunnel is
// found through the route the decision names.
func ownerIPRules(ctx context.Context, store *db.DB, decisions []wire.IngressDecision) ([]wire.IngressIPRule, error) {
	rules := []wire.IngressIPRule{}
	if len(decisions) == 0 {
		return rules, nil
	}
	routes := make([]string, 0, len(decisions))
	for _, d := range decisions {
		routes = append(routes, d.Binding.RouteID)
	}
	rows, err := store.Pool().Query(ctx, `SELECT r.id, a.allow_cidrs, a.deny_cidrs FROM tunnel_routes r
JOIN access_ip_rules a ON a.resource_kind='tunnel' AND a.resource_id=r.tunnel_id
WHERE r.id = ANY($1::text[])`, routes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type lists struct{ allow, deny []string }
	byRoute := map[string]lists{}
	for rows.Next() {
		var id string
		var l lists
		if err := rows.Scan(&id, &l.allow, &l.deny); err != nil {
			return nil, err
		}
		byRoute[id] = l
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	marks, err := publicLinkMarks(ctx, store, routes)
	if err != nil {
		return nil, err
	}
	seen := map[string]int{} // hostname -> index in rules: marks of every decision of a hostname add up
	for _, d := range decisions {
		key := d.Binding.RouteID
		l, ok := byRoute[key]
		var listed []string
		navigation := marks[key].gated && d.Binding.Audience == "public"
		if marks[key].listed && d.Binding.Audience == "public" {
			listed = []string{d.Binding.RouteID}
		}
		if !ok && !navigation && listed == nil {
			continue
		}
		if i, dup := seen[d.Binding.Hostname]; dup {
			rules[i].NavigationGated = rules[i].NavigationGated || navigation
			if listed != nil && !slices.Contains(rules[i].ListedRoutes, listed[0]) {
				rules[i].ListedRoutes = append(rules[i].ListedRoutes, listed[0])
			}
			continue
		}
		seen[d.Binding.Hostname] = len(rules)
		rules = append(rules, wire.IngressIPRule{Hostname: d.Binding.Hostname, Allow: l.allow, Deny: l.deny, NavigationGated: navigation, ListedRoutes: listed})
	}
	return rules, nil
}

// linkMarks says why the page loads of a public link sign in: the workspace's plan, or its owner's list of people.
type linkMarks struct{ gated, listed bool }

// publicLinkMarks finds the marks of the public HTTP routes of an edge's decisions: on the Free plan without the
// public_browser grant (workspace_navigation_gated), and with a saved list (public_link_limited).
func publicLinkMarks(ctx context.Context, store *db.DB, routes []string) (map[string]linkMarks, error) {
	rows, err := store.Pool().Query(ctx, `SELECT r.id, paperboat.workspace_navigation_gated('tunnel',t.id,t.account_id,t.owner_team_id),
 paperboat.public_link_limited('tunnel',t.id,r.id,t.account_id,t.owner_team_id)
FROM tunnel_routes r JOIN tunnels t ON t.id=r.tunnel_id
WHERE r.id = ANY($1::text[]) AND r.protocol='http' AND t.access_mode='public'`, routes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	marks := map[string]linkMarks{}
	for rows.Next() {
		var id string
		var m linkMarks
		if err := rows.Scan(&id, &m.gated, &m.listed); err != nil {
			return nil, err
		}
		marks[id] = m
	}
	return marks, rows.Err()
}
