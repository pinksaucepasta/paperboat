package ingressprojection

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	wire "github.com/pinksaucepasta/paperboat/shared/connectorprotocol"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/accountingauthority"
)

// leasedRoutes is what an edge may answer on the route of a temporary tunnel, whose id is the tunnel's own there. An edge's
// decision needs only that edge serving the route (its leased_tunnel_routes row: its observation of the route on a live
// carrier), never the tunnel's readiness (ready_at): the host reports that only once every holder serves, after a retry,
// so one slow holder kept the others refusing visitors (india/anvit 2026-12-17 02:40Z, ~6 s behind us-west-1). ngrok and
// cloudflared serve a name as soon as the agent's registration on that edge completes (ngrok-go
// internal/tunnel/client/session.go, cloudflared connection/control.go). A public tunnel whose owner saved a list of people
// keeps its public decision: the edge signs in its page loads only (controlplane.publicLinkMarks). Parameters: edge node,
// epoch, now, access mode, tunnel, hostname, native (the access mode is the tunnel's own, without the viewer rules).
const leasedIngressSQL = `
SELECT m.environment_id,p.account_id,a.carrier_tunnel_id,a.route_generation,a.route_id,a.route_generation,m.id,m.installation_generation,
 publication.hostname,p.target_scheme,p.target_address,a.edge_node_id,a.edge_process_epoch,a.connector_id,a.connector_session_id,
 a.process_generation,a.config_generation,a.route_generation,p.id,coalesce(p.owner_team_id,''),viewer_policy.viewer_policy_generation,
 LEAST($3::timestamptz+interval '10 seconds',a.expires_at,p.lease_deadline,p.user_deadline,identity.expires_at,n.registry_expires_at,n.last_heartbeat_at+interval '15 seconds')
FROM (SELECT tunnel_id,carrier_tunnel_id,route_generation,route_id,edge_node_id,edge_process_epoch,connector_id,
 connector_session_id,process_generation,config_generation,expires_at,machine_identity_public_key,0 AS place FROM leased_tunnel_routes
 UNION ALL ` + handoverLeasedRoutesSQL + `) a
JOIN leased_tunnels p ON p.id=a.tunnel_id
JOIN users owner ON owner.id=p.account_id AND owner.status='active'
JOIN user_machines m ON m.id=p.owner_machine_id AND m.user_id=p.account_id
JOIN control_environments env ON env.id=m.environment_id AND env.owner_user_id=p.account_id AND env.desired_state='active' AND env.revoked_at IS NULL
JOIN machine_control_sessions identity ON identity.machine_id=m.id AND identity.installation_generation=m.installation_generation
JOIN control_tunnel_nodes n ON n.id=a.edge_node_id AND n.process_epoch=a.edge_process_epoch
CROSS JOIN LATERAL (SELECT v.effective_access_mode,v.viewer_policy_generation FROM current_tunnel_route_viewer_policy v WHERE v.route_id=p.tunnel_route_id OFFSET 0) viewer_policy
JOIN LATERAL (
 SELECT substring(p.endpoint from 9) hostname WHERE paperboat.workspace_edge_mode(p.account_id,p.owner_team_id)='managed-only'
 UNION ALL
 SELECT d.hostname FROM tunnel_domains d WHERE d.tunnel_id=p.id AND d.route_id=p.tunnel_route_id AND d.match_type='exact'
 AND d.deleted_at IS NULL AND EXISTS(SELECT 1 FROM paperboat.workspace_domains wd WHERE wd.id=d.workspace_domain_id AND wd.ownership_state='verified') AND d.conflict_state='clear'
 AND d.certificate_state IN ('ready','renewing') AND d.certificate_reference IS NOT NULL
) publication ON true
WHERE a.edge_node_id=$1 AND a.edge_process_epoch=$2
 AND (CASE WHEN $7::boolean THEN p.access_mode ELSE viewer_policy.effective_access_mode END)=$4
 AND ($5::text='' OR p.id=$5) AND ($6::text='' OR publication.hostname=$6)
 AND p.terminal_state='active' AND p.lease_deadline>$3 AND (p.user_deadline IS NULL OR p.user_deadline>$3) AND a.expires_at>$3
 AND m.deleted_at IS NULL AND m.revoked_at IS NULL AND m.seat_state='occupied' AND m.state NOT IN ('pending','revoked','deleted')
 AND m.public_identity_key=a.machine_identity_public_key AND identity.issued_at<=$3 AND identity.expires_at>$3
 AND (p.owner_team_id IS NULL OR (paperboat.team_paid_entitled(p.owner_team_id) AND paperboat.workspace_tunnel_management_allowed(p.account_id,p.owner_team_id,p.id)))
 AND ((n.state='ready' AND n.ready) OR (n.state='draining' AND n.drain_deadline>$3)) AND n.roles @> ARRAY['edge']::text[] AND n.registry_expires_at>$3
 AND n.last_heartbeat_at>$3::timestamptz-interval '15 seconds' AND (n.drain_deadline IS NULL OR n.drain_deadline>$3)
 AND paperboat.node_route_eligible(n.id,p.account_id,p.tunnel_route_id)
 ORDER BY p.id,publication.hostname,a.place`

// handoverLeasedRoutesSQL lists, during a worker handover's bounded overlap (migrations 227, 228), the
// replaced carrier of a leased route's assignment and the new carrier before the edge has observed the route on it:
// the edge keeps the route on the old carrier until the new one serves it, so both stay authorized. The new
// carrier is authorized from its attach: the edge may hold the route on it before it reports the carrier up
// (Linux test VM vm1-1a6479a4-124638: 8 s of denials there).
// (make-before-break; Teleport keeps every agent connection of a node, lib/reversetunnel/local_cluster.go).
// leased_tunnel_routes itself lists the new carrier once observed. place orders them: the one the edge serves comes first.
const handoverLeasedRoutesSQL = `SELECT e.tunnel_id,COALESCE(c.admission->'binding'->>'tunnel_id',''),r.revision,x.route_id,
 x.edge_node_id,x.edge_process_epoch,COALESCE(c.admission->'binding'->>'connector_id',''),c.session_id,
 c.process_generation,COALESCE((c.admission->'binding'->>'config_generation')::bigint,0),c.expires_at,ra.public_identity_key,c.place
FROM endpoint_edge_assignments x
JOIN endpoint_routes r ON r.id=x.route_id
JOIN endpoints e ON e.id=x.endpoint_id AND e.kind='lease' AND e.desired_state='active'
JOIN tunnel_leases l ON l.tunnel_id=e.tunnel_id AND l.end_reason IS NULL AND (l.serves_until IS NULL OR l.serves_until>now())
JOIN runtime_carrier_attachments ra ON ra.machine_id=e.agent_machine_id AND ra.edge_node_id=x.edge_node_id
 AND ra.edge_process_epoch=x.edge_process_epoch AND ra.previous_until>now() AND ra.previous_admission->'binding'->>'session_id'=x.previous_carrier_session_id
JOIN control_tunnel_nodes n ON n.id=x.edge_node_id AND n.process_epoch=x.edge_process_epoch AND n.last_heartbeat_at>now()-interval '30 seconds'
CROSS JOIN LATERAL (
 SELECT ra.previous_admission AS admission,x.previous_carrier_session_id AS session_id,
  (ra.previous_admission->'binding'->>'process_generation')::bigint AS process_generation,ra.previous_until AS expires_at,1 AS place
 UNION ALL
 SELECT ra.admission,ra.session_id,ra.worker_generation,ra.expires_at,2 WHERE ra.session_id=x.carrier_session_id AND NOT x.observed_ready
) c
WHERE x.desired='active' AND EXISTS(SELECT 1 FROM user_machines m WHERE m.id=e.agent_machine_id AND m.revoked_at IS NULL AND m.deleted_at IS NULL)`

func (s SQLIngressSource) publicLeases(ctx context.Context, node, epoch string) ([]wire.IngressDecision, error) {
	return s.projectLeases(ctx, node, epoch, "public", "", "", nil)
}

// NativeLease is called only after independently verifying the native grant.
func (s SQLIngressSource) NativeLease(ctx context.Context, node, epoch string, evidence wire.PrivateAccessOpen) (wire.IngressDecision, error) {
	q := evidence.Request
	if evidence.Validate(time.Time{}) != nil || q.ResourceKind != "tunnel" || q.Protocol != "http" || !wire.LeasedRoute(q.ResourceID, q.RouteID) || q.OperationID != q.RouteID || q.SessionGeneration != 1 || q.AssignmentGeneration != 1 {
		return wire.IngressDecision{}, wire.ErrIngressDenied
	}
	out, err := s.projectLeases(ctx, node, epoch, "private", q.ResourceID, q.Host, &evidence)
	if err != nil {
		return wire.IngressDecision{}, err
	}
	if len(out) != 1 {
		return wire.IngressDecision{}, wire.ErrIngressDenied
	}
	return out[0], nil
}

// Lease is the decision a browser sign-in or access key on a temporary tunnel stands on; audience is the mode the edge
// serves the route in ("public" where only page loads sign in). It records no accounting binding: the caller's grant does.
func (s SQLIngressSource) Lease(ctx context.Context, node, epoch, audience, tunnel, hostname string) (wire.IngressDecision, error) {
	if wire.ValidateIdentifier(node) != nil || wire.ValidateOpaqueEpoch(epoch) != nil || wire.ValidateIdentifier(tunnel) != nil || hostname == "" || len(hostname) > 253 {
		return wire.IngressDecision{}, wire.ErrIngressDenied
	}
	s.ReadOnly = true
	out, err := s.projectLeases(ctx, node, epoch, audience, tunnel, hostname, nil)
	if err != nil {
		return wire.IngressDecision{}, err
	}
	if len(out) == 0 {
		return wire.IngressDecision{}, wire.ErrIngressDenied
	}
	d := out[0] // a handover's overlap has two; the one the edge serves is first
	d.Binding.Audience = audience
	return d, nil
}

func (s SQLIngressSource) projectLeases(ctx context.Context, node, epoch, audience, tunnel, hostname string, evidence *wire.PrivateAccessOpen) (decisions []wire.IngressDecision, resultErr error) {
	now := time.Now().UTC()
	rows, finish, err := queryInWrittenJoinOrder(ctx, s.DB.SQL(), leasedIngressSQL, node, epoch, now, audience, tunnel, hostname, evidence != nil)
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
			resultErr = errors.Join(resultErr, fmt.Errorf("close leased ingress rows: %w", closeErr))
		}
	}()
	out := []wire.IngressDecision{}
	teams := []string{}
	for rows.Next() {
		var d wire.IngressDecision
		var team string
		b := &d.Binding
		if err := rows.Scan(&b.EnvironmentID, &b.AccountID, &b.TunnelID, &b.ResourceGeneration, &b.RouteID, &b.RouteGeneration, &b.HostID, &b.InstallationGeneration, &b.Hostname, &b.OriginScheme, &b.OriginAddress, &d.EdgeNodeID, &d.EdgeProcessEpoch, &d.ConnectorID, &d.SessionID, &d.ProcessGeneration, &d.ConfigGeneration, &d.AssignmentGeneration, &b.PublicationID, &team, &d.PolicyGeneration, &d.ExpiresAt); err != nil {
			return nil, err
		}
		// In a worker handover's overlap the route is projected on both carriers; a native stream names the one it
		// rides, and the other carrier's row is not its decision (it failed validation and refused the stream).
		if evidence != nil && d.SessionID != evidence.Request.CarrierSessionID {
			continue
		}
		b.Lifecycle = wire.TunnelEphemeral
		b.Audience = "public" // a viewer's decision names its viewer later (Lease, browseringress), as RestrictedRoute's does
		if evidence != nil {
			b.Audience = audience
		}
		b.ConnectionMethod = "edge"
		b.Protocol = "http"
		b.PathPrefix = "/"
		b.TargetID = b.RouteID
		b.TargetGeneration = b.ResourceGeneration
		b.PublicationGeneration = b.ResourceGeneration
		b.TLSVerification = "not_applicable"
		if b.OriginScheme == "https" {
			b.TLSVerification = "system"
		}
		if b.OriginScheme != "unix" && b.OriginScheme != "file" {
			host, port, err := net.SplitHostPort(b.OriginAddress)
			if err != nil {
				if err = s.rowFailed(ctx, "lease_origin", b.RouteID, b.Hostname, wire.ErrIngressDenied); err != nil {
					return nil, err
				}
				continue
			}
			if host == "localhost" {
				host = "127.0.0.1"
			}
			b.OriginAddress = net.JoinHostPort(host, port)
		}
		d.Action = "view"
		d.IssuedAt = now
		d.DecisionID = "decision_" + uuid.NewString()
		if evidence != nil {
			q := evidence.Request
			d.NativeAuthorization = evidence
			d.PolicyGeneration = b.ResourceGeneration
			d.AssignmentGeneration = q.AssignmentGeneration
			d.PrincipalID = q.MachineID
			d.GrantID = q.Nonce
			d.GrantGeneration = q.InstallationGeneration
			if q.ExpiresAt.Before(d.ExpiresAt) {
				d.ExpiresAt = q.ExpiresAt
			}
		}
		if err := d.Validate(now); err != nil {
			if err = s.rowFailed(ctx, "lease_projection", b.RouteID, b.Hostname, err); err != nil {
				return nil, err
			}
			continue
		}
		out = append(out, d)
		teams = append(teams, team)
	}
	rowsErr := rows.Err()
	closeErr := closeRows()
	if closeErr != nil {
		closeErr = fmt.Errorf("close leased ingress rows: %w", closeErr)
	}
	if rowsErr != nil || closeErr != nil {
		return nil, errors.Join(rowsErr, closeErr)
	}
	if s.ReadOnly {
		return out, nil
	}
	bindings := make([]accountingauthority.Binding, len(out))
	for i, d := range out {
		b := d.Binding
		authority := fmt.Sprintf("public:%s:%d", b.PublicationID, b.PublicationGeneration)
		if evidence != nil {
			authority = "grant:" + evidence.Request.Nonce
		}
		bindings[i] = accountingauthority.Binding{ID: authority, Node: d.EdgeNodeID, Environment: b.EnvironmentID, Route: b.RouteID, Revision: int64(b.RouteGeneration), User: b.AccountID, Team: teams[i], IssuedAt: d.IssuedAt, ExpiresAt: d.ExpiresAt}
	}
	results := accountingauthority.RecordMany(ctx, s.DB, bindings, s.Quota)
	admitted := out[:0]
	for i, d := range out {
		b := d.Binding
		err := results[i]
		if t, throttled := throttleOf(err); throttled {
			if s.Throttled != nil {
				*s.Throttled = append(*s.Throttled, wire.IngressThrottle{Hostname: b.Hostname, Workspace: t.Workspace, ResetsAt: t.ResetsAt})
			}
		} else if err != nil {
			if err = s.rowFailed(ctx, "lease_accounting", b.RouteID, b.Hostname, err); err != nil {
				return nil, err
			}
			continue
		}
		admittedRoute(ctx, b.RouteID)
		admitted = append(admitted, d)
	}
	return admitted, nil
}
