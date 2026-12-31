// Package ingressprojection projects the current publication authority into the exact connector and
// target that an edge may forward to: each tunnel route, of a lasting or a temporary tunnel, yields a restricted route. The result must be combined with an independently checked browser or native grant;
// it never authorizes a viewer by itself.
package ingressprojection

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"time"

	wire "github.com/pinksaucepasta/paperboat/shared/connectorprotocol"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/accountingauthority"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// SQLIngressSource projects current publication authority and retains its minimal
// accounting binding for delayed signed usage.
type SQLIngressSource struct {
	DB    *db.DB
	Quota accountingauthority.QuotaChecker
	// Unavailable, when set, receives the hostname of each route withheld for the server's own failure, so the edge
	// answers its visitors 503, not the 404 of a name that does not exist.
	Unavailable *[]wire.IngressUnavailable
	// Throttled, when set, receives each admitted public route whose workspace used its fair-use
	// bandwidth: the route stays in the projection and the edge slows it (never an authority).
	Throttled *[]wire.IngressThrottle
	// ReadOnly projects without retaining accounting bindings: a replacement server's warm-up primes the queries
	// and must not take the edges' accounting locks while the serving server answers their pulls (2026-11-12 19:54Z
	// and 19:57Z: the old server's desired-state answers waited on the warm-up's locks and 40001s, edges hit 2 s).
	ReadOnly bool
	// edge marks an edge's complete snapshot (Edge): there one route whose decision cannot be
	// issued is withheld and named in the log instead of failing every route on that edge.
	edge bool
}

// rowFailed handles one route's failure inside a projection. In an edge snapshot a route whose
// own data cannot yield a decision (ErrIngressDenied, ErrInvalidInput, an accounting binding that
// cannot be retained) is withheld, which denies that route alone, and the cause is named. Any other
// failure, and every failure outside an edge snapshot, fails the projection.
func (s SQLIngressSource) rowFailed(ctx context.Context, stage, routeID, hostname string, err error) error {
	if !s.edge {
		return err
	}
	if !(errors.Is(err, wire.ErrIngressDenied) || errors.Is(err, wire.ErrInvalidInput) || errors.Is(err, accountingauthority.ErrUnavailable) || errors.Is(err, sql.ErrNoRows)) {
		slog.WarnContext(ctx, "ingress snapshot failed", "component", "paperboat-server", "operation", "edge_ingress", "stage", stage, "route_id", routeID, "cause", err.Error())
		return err
	}
	// A denial or invalid route is the route's own data. Accounting that cannot retain its binding, or a payer row the
	// projection cannot find, is ours: every visitor of that one route gets a 404 meanwhile, so it reaches the tracker,
	// once per streak of that route (withheldRoutes), which the route's next admission ends.
	if errors.Is(err, accountingauthority.ErrUnavailable) || errors.Is(err, sql.ErrNoRows) {
		supportreport.CaptureStreak(ctx, &withheldRoutes, routeID, "http_edge", "edge_route_assignment", "edge_admission_unavailable", err)
		if s.Unavailable != nil {
			*s.Unavailable = append(*s.Unavailable, wire.IngressUnavailable{Hostname: hostname})
		}
	}
	slog.WarnContext(ctx, "ingress decision withheld", "component", "paperboat-server", "operation", "edge_ingress", "stage", stage, "route_id", routeID, "cause", err.Error())
	return nil
}

// withheldRoutes holds the streaks of routes withheld for an internal failure, one per route id.
var withheldRoutes reporting.Streaks

// admittedRoute ends routeID's withheld streak.
func admittedRoute(ctx context.Context, routeID string) {
	supportreport.EndStreak(ctx, &withheldRoutes, routeID, "http_edge")
}

func (s SQLIngressSource) Edge(ctx context.Context, nodeID, epoch string) ([]wire.IngressDecision, error) {
	if wire.ValidateIdentifier(nodeID) != nil || wire.ValidateOpaqueEpoch(epoch) != nil {
		return nil, wire.ErrInvalidInput
	}
	s.edge = true
	return s.project(ctx, nodeID, epoch, "public", "", "")
}

// engineTunnelIngressSQL projects the public (or, for a browser grant, the restricted) authority of
// tunnel routes served on the endpoint engine (PLAN 3a step 4) for one edge process: the route
// rides on the agent's runtime carrier, so the decision's connector, session, generations and
// tunnel id are that carrier's identity, which is what the edge's stream preface carries. The route
// id names the tunnel route. A temporary tunnel is served only while its lease runs. Parameters: now, edge node, edge epoch, audience, route, hostname.
const engineTunnelIngressSQL = `
WITH valid_carrier AS MATERIALIZED (
 -- The edge's valid carriers in one pass; the account's edge eligibility runs once per account, not once per route.
 SELECT paperboat.runtime_carriers_valid($2, $3, false) AS route_id
), managed_account AS MATERIALIZED (
 SELECT DISTINCT t.account_id, t.owner_team_id FROM endpoint_edge_assignments x
 JOIN endpoints e ON e.id = x.endpoint_id JOIN tunnels t ON t.id = e.tunnel_id
 WHERE x.edge_node_id = $2 AND x.edge_process_epoch = $3 AND x.desired = 'active'
   AND paperboat.workspace_edge_mode(t.account_id, t.owner_team_id) = 'managed-only'
   AND paperboat.node_workspace_edge_eligible($2, t.account_id, t.owner_team_id)
)
SELECT t.account_id,environment.id,(ra.admission->'binding'->>'tunnel_id'),t.generation,r.id,r.generation,ra.machine_id,m.installation_generation,
 publication.hostname,CASE WHEN r.protocol IN ('tcp','udp','tls') THEN '' ELSE COALESCE(r.path_prefix,'/') END,r.origin_scheme,r.origin_address,
 r.tls_verification,COALESCE(r.tls_server_name,''),COALESCE(r.tls_ca,''),COALESCE(r.mtls_credential_reference,''),COALESCE(r.tls_pin,''),
 COALESCE(r.public_tcp_listener_id,''),COALESCE(r.public_tcp_port,0),
 CASE WHEN r.protocol IN ('tcp','udp') THEN paperboat.edge_entry_v1($2,t.account_id,t.owner_team_id,t.entry_region) ELSE '' END,
 r.protocol,CASE WHEN r.protocol='udp' THEN r.idle_timeout_ms ELSE 0 END,COALESCE(r.service_id,''),
 publication.publication_id,publication.publication_generation,
 x.edge_node_id,x.edge_process_epoch,(c.admission->'binding'->>'connector_id'),c.session_id,c.process_generation,
 (c.admission->'binding'->>'config_generation')::bigint,c.generation,viewer_policy.viewer_policy_generation,
 LEAST($1::timestamptz + interval '10 seconds',t.expires_at,l.lease_deadline,identity.expires_at,c.expires_at,node.registry_expires_at,node.last_heartbeat_at+interval '15 seconds')
FROM endpoint_edge_assignments x
JOIN endpoints e ON e.id=x.endpoint_id AND e.desired_state='active'
JOIN tunnels t ON t.id=e.tunnel_id
JOIN users owner ON owner.id=t.account_id
LEFT JOIN tunnel_leases l ON l.tunnel_id=t.id
JOIN endpoint_routes er ON er.id=x.route_id
JOIN tunnel_routes r ON r.id=er.tunnel_route_id AND r.tunnel_id=t.id
-- A lateral lookup by route id, fenced (OFFSET 0): under this query's written join order a plain join to the view
-- recomputed it over every route in the database for each row.
CROSS JOIN LATERAL (SELECT v.effective_access_mode,v.viewer_policy_generation FROM paperboat.current_tunnel_route_viewer_policy v WHERE v.route_id=r.id OFFSET 0) viewer_policy
JOIN LATERAL (
 SELECT COALESCE(r.match_hostname,'*.'||r.wildcard_suffix,substring(t.stable_endpoint from 9)) AS hostname,r.id AS publication_id,r.generation AS publication_generation
 WHERE EXISTS(SELECT 1 FROM paperboat.tunnel_has_name(t.id,COALESCE(r.match_hostname,'*.'||r.wildcard_suffix,substring(t.stable_endpoint from 9))) n
  WHERE n.custom OR r.protocol IN ('tcp','udp') OR paperboat.workspace_edge_mode(t.account_id,t.owner_team_id)='managed-only')
 UNION ALL
 SELECT d.hostname,d.id,d.generation FROM tunnel_domains d
 WHERE r.protocol IN ('http','tls') AND d.account_id=t.account_id
   AND d.route_id=r.id AND d.tunnel_id=r.tunnel_id AND d.deleted_at IS NULL
   AND EXISTS(SELECT 1 FROM paperboat.workspace_domains wd WHERE wd.id=d.workspace_domain_id AND wd.ownership_state='verified') AND d.conflict_state='clear' AND (d.match_type='exact' OR r.protocol='http')
   AND d.hostname<>COALESCE(r.match_hostname,'*.'||r.wildcard_suffix,substring(t.stable_endpoint from 9))
   AND (r.protocol='http' OR (d.certificate_strategy='none' AND d.certificate_state='not_applicable'))
 UNION ALL
 -- The name an address change is moving the tunnel to is served next to the old one until every edge confirms it
 -- (tunnelv1.SettleAddressMoves); like the route's snapshot binding of the same name, it sits under the platform wildcard.
 SELECT h.hostname,'mv'||substr(md5(h.hostname),1,24),r.generation FROM tunnel_address_holds h
 WHERE h.tunnel_id=t.id AND h.kind='incoming' AND r.protocol='http' AND r.match_type='managed' AND r.match_hostname=substring(t.stable_endpoint from 9)
  AND paperboat.workspace_edge_mode(t.account_id,t.owner_team_id)='managed-only'
) publication ON true
JOIN runtime_carrier_attachments ra ON ra.machine_id=e.agent_machine_id AND ra.edge_node_id=x.edge_node_id
 AND ra.edge_process_epoch=x.edge_process_epoch
 AND ra.agent_capabilities @> ARRAY['endpoints','tunnel_endpoints']::text[]
-- The assignment's carrier, and during a worker handover's bounded overlap the carrier it replaced: the edge
-- keeps the route there until the new carrier serves it (migrations 227, 228).
CROSS JOIN LATERAL (
 SELECT ra.admission,ra.session_id,ra.worker_generation AS process_generation,x.generation,ra.expires_at WHERE ra.session_id=x.carrier_session_id
 UNION ALL
 SELECT ra.previous_admission,x.previous_carrier_session_id,(ra.previous_admission->'binding'->>'process_generation')::bigint,
  x.previous_generation,ra.previous_until
 WHERE ra.previous_until>$1 AND ra.previous_admission->'binding'->>'session_id'=x.previous_carrier_session_id
) c
JOIN user_machines m ON m.id=ra.machine_id AND m.user_id=t.account_id
JOIN control_environments environment ON environment.id=m.environment_id AND environment.owner_user_id=t.account_id AND environment.workspace_id=m.id
JOIN machine_control_sessions identity ON identity.machine_id=m.id AND identity.installation_generation=m.installation_generation
JOIN control_tunnel_nodes node ON node.id=x.edge_node_id AND node.process_epoch=x.edge_process_epoch
WHERE x.edge_node_id=$2 AND x.edge_process_epoch=$3 AND x.desired='active' AND node.tunnel_endpoints_epoch=x.edge_process_epoch
 AND ra.route_id IN (SELECT route_id FROM valid_carrier)
 AND (t.owner_team_id IS NULL OR (paperboat.team_paid_entitled(t.owner_team_id) AND paperboat.workspace_tunnel_stands(t.account_id,t.owner_team_id,t.id)))
 -- A personal public tunnel stops while its owner's own policy denies public ones there; few policies have such a rule.
 AND (t.owner_team_id IS NOT NULL OR t.access_mode<>'public' OR NOT EXISTS(SELECT 1 FROM paperboat.workspace_policies w JOIN paperboat.workspace_policy_rules d ON d.policy_id=w.id AND d.action='public_tunnel' AND d.deny
  WHERE w.owner_account=m.user_id) OR NOT paperboat.tunnel_public_denied(t.account_id,NULL,m.id))
 AND (l.tunnel_id IS NULL OR (l.end_reason IS NULL AND l.lease_deadline>$1))
 -- A tunnel of a published service serves while the service is there and the tunnel's owner reaches it.
 AND (r.service_id IS NULL OR paperboat.tunnel_service_stands(r.service_id,t.account_id,t.owner_team_id,ra.machine_id,r.origin_address))
 AND t.desired_state='active' AND t.deleted_at IS NULL AND (t.expires_at IS NULL OR t.expires_at>$1)
 AND (owner.status='active' OR m.owner_team_id=t.owner_team_id) -- a team's own does not end with the account of who added the machine
 AND environment.desired_state='active' AND environment.revoked_at IS NULL
 AND viewer_policy.effective_access_mode=$4
 AND ($5::text='' OR r.id=$5)
 AND ($6::text='' OR publication.hostname IN ($6,'*.'||substring($6::text from strpos($6,'.')+1)))
 AND r.desired_state='active' AND r.deleted_at IS NULL AND r.protocol IN ('http','tcp','udp','tls') AND paperboat.tunnel_path_prefix_valid(r.path_prefix)
 AND (r.protocol<>'tls' OR r.match_hostname=substring(t.stable_endpoint from 9))
 AND (r.match_type IN ('managed','exact','one_label_wildcard') OR ($4<>'public' AND r.match_type='catch_all'))
 AND ((r.protocol='http' AND r.origin_scheme IN ('http','https','h2c','unix','file')) OR (r.protocol IN ('tcp','tls') AND r.origin_scheme='tcp') OR (r.protocol='udp' AND r.origin_scheme='udp'))
 AND r.tls_verification IN ('not_applicable','system','custom_ca','insecure','pinned')
 AND m.deleted_at IS NULL AND m.revoked_at IS NULL AND m.state NOT IN ('pending','revoked','deleted')
 AND m.seat_state='occupied' AND m.public_identity_key=ra.public_identity_key
 AND identity.issued_at<=$1 AND identity.expires_at>$1
 AND node.registry_expires_at>$1 AND node.roles @> ARRAY['edge']::text[]
 -- A managed-only account eligible on this edge is node_route_eligible by
 -- its definition; anything else takes the full check.
 AND (EXISTS(SELECT 1 FROM managed_account ma WHERE ma.account_id=t.account_id AND ma.owner_team_id IS NOT DISTINCT FROM t.owner_team_id)
  OR paperboat.node_route_eligible(node.id,t.account_id,r.id))
 -- A draining edge keeps serving the routes it already holds until its drain deadline (nodedrain.go); new placement
 -- avoids it elsewhere. Same gate as the canonical route snapshot (control_plane.sql) and endpoints/edge.go.
 AND ((node.state='ready' AND node.ready=true) OR (node.state='draining' AND node.drain_deadline>$1))
 AND (node.drain_deadline IS NULL OR node.drain_deadline>$1) AND node.last_heartbeat_at>$1::timestamptz-interval '15 seconds'
ORDER BY x.route_id,publication.hostname,publication.publication_id`

// queryInWrittenJoinOrder runs one ingress projection in a read-only transaction that keeps the
// query's written join order. The projections join about fifteen tables, views and inlined
// functions; the planner's join search took 4.5 s per edge pull under load (prod 2026-10-23,
// 13 ms to execute), so edges timed out and every pull answered 503. Both projections are written
// starting from the edge's assignments, which is also the best plan. finish closes the rows and
// ends the transaction.
func queryInWrittenJoinOrder(ctx context.Context, database *sql.DB, query string, args ...any) (*sql.Rows, func() error, error) {
	tx, err := database.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	for _, setting := range []string{`SET LOCAL join_collapse_limit=1`, `SET LOCAL from_collapse_limit=1`} {
		if _, err = tx.ExecContext(ctx, setting); err != nil {
			return nil, nil, errors.Join(err, tx.Rollback())
		}
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, nil, errors.Join(err, tx.Rollback())
	}
	return rows, func() error {
		closeErr := rows.Close()
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			return errors.Join(closeErr, rollbackErr)
		}
		return closeErr
	}, nil
}

func (s SQLIngressSource) project(ctx context.Context, nodeID, epoch, audience, routeID, hostname string) (decisions []wire.IngressDecision, resultErr error) {
	if ctx == nil || s.DB == nil || s.DB.SQL() == nil {
		return nil, wire.ErrInvalidInput
	}
	now := time.Now().UTC()
	out, err := s.scanIngressRows(ctx, now, engineTunnelIngressSQL, now, nodeID, epoch, audience, routeID, hostname)
	if err != nil {
		return nil, err
	}
	if audience == "public" {
		admitted, err := s.admitPublic(ctx, out)
		if err != nil {
			return nil, err
		}
		out = admitted
	}
	if hostname != "" {
		out = atHost(out, hostname)
	}
	return out, nil
}

// atHost keeps the decisions of a route at hostname: those under its own name, or without any those of the wildcard over it,
// bound to the one name asked for.
func atHost(decisions []wire.IngressDecision, hostname string) []wire.IngressDecision {
	named := slices.DeleteFunc(slices.Clone(decisions), func(d wire.IngressDecision) bool { return d.Binding.Hostname != hostname })
	if len(named) != 0 {
		return named
	}
	for i := range decisions {
		decisions[i].Binding.Hostname = hostname
	}
	return decisions
}

// scanIngressRows runs one ingress projection query and completes each row into a decision.
func (s SQLIngressSource) scanIngressRows(ctx context.Context, now time.Time, query string, args ...any) (decisions []wire.IngressDecision, resultErr error) {
	rows, finish, err := queryInWrittenJoinOrder(ctx, s.DB.SQL(), query, args...)
	if err != nil {
		return nil, err
	}
	rowsClosed := false
	closeRows := func() error {
		if rowsClosed {
			return nil
		}
		rowsClosed = true
		return finish()
	}
	defer func() {
		if closeErr := closeRows(); closeErr != nil {
			decisions = nil
			resultErr = errors.Join(resultErr, fmt.Errorf("close connector ingress rows: %w", closeErr))
		}
	}()
	out := make([]wire.IngressDecision, 0)
	for rows.Next() {
		var d wire.IngressDecision
		var routeCA string
		b := &d.Binding
		if err = rows.Scan(&b.AccountID, &b.EnvironmentID, &b.TunnelID, &b.ResourceGeneration, &b.RouteID, &b.RouteGeneration, &b.HostID, &b.InstallationGeneration, &b.Hostname, &b.PathPrefix, &b.OriginScheme, &b.OriginAddress, &b.TLSVerification, &b.TLSServerName, &routeCA, &b.MTLSCredentialReference, &b.TLSPin, &b.ListenerID, &b.PublicPort, &b.Entry, &b.Protocol, &b.IdleTimeoutMS, &b.ServiceID, &b.PublicationID, &b.PublicationGeneration, &d.EdgeNodeID, &d.EdgeProcessEpoch, &d.ConnectorID, &d.SessionID, &d.ProcessGeneration, &d.ConfigGeneration, &d.AssignmentGeneration, &d.PolicyGeneration, &d.ExpiresAt); err != nil {
			return nil, err
		}
		b.TLSCASHA256 = wire.OriginCAFingerprint(routeCA) // the agent checks the CA it has against the one authorized
		if err = completeIngressProjection(&d, now); err != nil {
			if err = s.rowFailed(ctx, "projection", d.Binding.RouteID, d.Binding.Hostname, err); err != nil {
				return nil, err
			}
			continue
		}
		out = append(out, d)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if err = closeRows(); err != nil {
		return nil, fmt.Errorf("close connector ingress rows: %w", err)
	}
	return out, nil
}

// throttleOf reports an exact throttle answer (never one joined with another failure): the workspace
// and the allowance's reset time.
func throttleOf(err error) (*accountingauthority.ThrottledError, bool) {
	t, ok := err.(*accountingauthority.ThrottledError)
	return t, ok
}

func completeIngressProjection(d *wire.IngressDecision, now time.Time) error {
	b := &d.Binding
	// Route owns its exact target and owner publication in the existing schema;
	// these aliases preserve generation fencing without inventing another owner.
	b.TargetID = b.RouteID
	b.TargetGeneration = b.RouteGeneration
	if b.PublicationID == "" {
		b.PublicationID = b.RouteID
	}
	if b.PublicationGeneration == 0 {
		b.PublicationGeneration = b.RouteGeneration
	}
	b.Audience = "public"
	b.ConnectionMethod = "edge"
	if b.OriginScheme != "unix" && b.OriginScheme != "file" {
		host, port, err := net.SplitHostPort(b.OriginAddress)
		if err != nil {
			return wire.ErrIngressDenied
		}
		if strings.EqualFold(host, "localhost") {
			host = "127.0.0.1"
		}
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			b.OriginAddress = net.JoinHostPort(ip.String(), port)
		} else if !wire.ServiceOriginAllowed(b.ServiceID, b.OriginAddress) {
			return wire.ErrIngressDenied
		}
	}
	d.Action = "view"
	d.IssuedAt = now
	id, err := uuid.NewRandom()
	if err != nil {
		return err
	}
	d.DecisionID = "decision_" + id.String()
	return d.Validate(now)
}

// RestrictedRoute returns the exact current connector/target projection for
// the hostname already authorized by the browser grant.
// The caller must compose it with independently checked browser grant authority;
// this method never issues a viewer grant or trusts a claimed principal.
func (s SQLIngressSource) RestrictedRoute(ctx context.Context, nodeID, epoch, audience, routeID, hostname string) (wire.IngressDecision, error) {
	if wire.ValidateIdentifier(nodeID) != nil || wire.ValidateOpaqueEpoch(epoch) != nil || wire.ValidateIdentifier(routeID) != nil || (hostname == "" || len(hostname) > 253) || (audience != "private" && audience != "team") {
		return wire.IngressDecision{}, wire.ErrIngressDenied
	}
	rows, err := s.project(ctx, nodeID, epoch, audience, routeID, hostname)
	if err != nil {
		return wire.IngressDecision{}, err
	}
	d, err := s.servedCarrier(ctx, nodeID, rows)
	if err != nil {
		return wire.IngressDecision{}, err
	}
	d.Binding.Audience = audience
	return d, nil
}

// servedCarrier picks the one decision of a single-route lookup. During a carrier handover's overlap (a worker
// restart re-attaches with a new session; migrations 227, 228) the projection holds the route on both carriers, and
// the edge keeps serving the old one until it observes the new one ready: the decision must name the carrier the edge
// serves, or a lookup in the overlap found two rows and refused the owner (prod 2026-12-02 14:30:16Z, no_edge_decision).
func (s SQLIngressSource) servedCarrier(ctx context.Context, nodeID string, rows []wire.IngressDecision) (wire.IngressDecision, error) {
	if len(rows) == 2 && rows[0].SessionID != rows[1].SessionID && rows[0].AssignmentGeneration != rows[1].AssignmentGeneration {
		current, previous := rows[0], rows[1]
		if previous.AssignmentGeneration > current.AssignmentGeneration {
			current, previous = previous, current
		}
		// The edge's route worker reports the assignment ready once its route rides the new carrier (endpoints/edge.go).
		var ready bool
		err := s.DB.SQL().QueryRowContext(ctx, `SELECT observed_ready FROM endpoint_edge_assignments WHERE edge_node_id=$1 AND edge_process_epoch=$2 AND carrier_session_id=$3 AND generation=$4`, nodeID, current.EdgeProcessEpoch, current.SessionID, current.AssignmentGeneration).Scan(&ready)
		if errors.Is(err, sql.ErrNoRows) { // the assignment moved on since the projection: neither carrier is current
			return wire.IngressDecision{}, wire.ErrIngressDenied
		}
		if err != nil {
			return wire.IngressDecision{}, err
		}
		if ready {
			return current, nil
		}
		return previous, nil
	}
	if len(rows) != 1 {
		return wire.IngressDecision{}, wire.ErrIngressDenied
	}
	return rows[0], nil
}

// NavigationGatedRoute is the decision a browser sign-in on a public HTTP tunnel route of the Free plan stands on:
// the route's public projection, bound to the private audience of the sign-in. The edge checks it only as the page-load
// gate; the request itself rides the route's public decision.
func (s SQLIngressSource) NavigationGatedRoute(ctx context.Context, nodeID, epoch, routeID, hostname string) (wire.IngressDecision, error) {
	if wire.ValidateIdentifier(nodeID) != nil || wire.ValidateOpaqueEpoch(epoch) != nil || wire.ValidateIdentifier(routeID) != nil || (hostname == "" || len(hostname) > 253) {
		return wire.IngressDecision{}, wire.ErrIngressDenied
	}
	rows, err := s.project(ctx, nodeID, epoch, "public", routeID, hostname)
	if err != nil {
		return wire.IngressDecision{}, err
	}
	d, err := s.servedCarrier(ctx, nodeID, rows)
	if err != nil {
		return wire.IngressDecision{}, err
	}
	if d.Binding.Protocol != "http" {
		return wire.IngressDecision{}, wire.ErrIngressDenied
	}
	d.Binding.Audience = "private"
	return d, nil
}

// admitPublic keeps the decisions whose workspace is paid up and inside its bandwidth allowance, and records each
// admitted binding with the accounting authority: one lookup of every route's payer and one group admission per pull
// (a pull re-admits every route the edge serves, and 1,000 of them one by one outlived the decisions: F21-168).
func (s SQLIngressSource) admitPublic(ctx context.Context, decisions []wire.IngressDecision) ([]wire.IngressDecision, error) {
	if len(decisions) == 0 {
		return decisions, nil
	}
	hosts, environments, accounts, routes := make([]string, len(decisions)), make([]string, len(decisions)), make([]string, len(decisions)), make([]string, len(decisions))
	for i, d := range decisions {
		b := d.Binding
		hosts[i], environments[i], accounts[i], routes[i] = b.HostID, b.EnvironmentID, b.AccountID, b.RouteID
	}
	type payer struct {
		team     string
		entitled bool
	}
	payers := map[string]payer{}
	rows, err := s.DB.Pool().Query(ctx, `SELECT r.id,coalesce(t.owner_team_id,m.owner_team_id,''),coalesce(t.owner_team_id,m.owner_team_id) IS NULL OR paperboat.team_paid_entitled(coalesce(t.owner_team_id,m.owner_team_id))
FROM unnest($1::text[],$2::text[],$3::text[],$4::text[]) AS q(host,environment,account,route)
JOIN user_machines m ON m.id=q.host AND m.environment_id=q.environment AND m.user_id=q.account
JOIN tunnel_routes r ON r.id=q.route JOIN tunnels t ON t.id=r.tunnel_id`, hosts, environments, accounts, routes)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var route string
		var p payer
		if err = rows.Scan(&route, &p.team, &p.entitled); err != nil {
			rows.Close()
			return nil, err
		}
		payers[route] = p
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}
	var entitledIdx []int
	for i, d := range decisions {
		p, ok := payers[d.Binding.RouteID]
		if !ok {
			if err = s.rowFailed(ctx, "entitlement", d.Binding.RouteID, d.Binding.Hostname, sql.ErrNoRows); err != nil {
				return nil, err
			}
			continue
		}
		if !p.entitled {
			continue
		}
		entitledIdx = append(entitledIdx, i)
	}
	if s.ReadOnly {
		admitted := make([]wire.IngressDecision, 0, len(entitledIdx))
		for _, i := range entitledIdx {
			admitted = append(admitted, decisions[i])
		}
		return admitted, nil
	}
	bindings := make([]accountingauthority.Binding, len(entitledIdx))
	for k, i := range entitledIdx {
		d := decisions[i]
		b := d.Binding
		bindings[k] = accountingauthority.Binding{ID: fmt.Sprintf("public:%s:%d", b.PublicationID, b.PublicationGeneration), Node: d.EdgeNodeID, Environment: b.EnvironmentID, Route: b.RouteID, Revision: int64(b.RouteGeneration), User: b.AccountID, Team: payers[b.RouteID].team, IssuedAt: d.IssuedAt, ExpiresAt: d.ExpiresAt}
	}
	results := accountingauthority.RecordMany(ctx, s.DB, bindings, s.Quota)
	admitted := make([]wire.IngressDecision, 0, len(entitledIdx))
	for k, i := range entitledIdx {
		d := decisions[i]
		b := d.Binding
		if err = results[k]; err != nil {
			t, throttled := throttleOf(err)
			if !throttled {
				if err = s.rowFailed(ctx, "accounting", b.RouteID, b.Hostname, err); err != nil {
					return nil, err
				}
				continue
			}
			if s.Throttled != nil {
				*s.Throttled = append(*s.Throttled, wire.IngressThrottle{Hostname: b.Hostname, Workspace: t.Workspace, ResetsAt: t.ResetsAt})
			}
		}
		admittedRoute(ctx, b.RouteID)
		admitted = append(admitted, d)
	}
	return admitted, nil
}
