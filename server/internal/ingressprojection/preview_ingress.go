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

// Public preview authority comes from the admitted owner publication, not a
// browser viewer grant. An edge's decision needs only that edge serving the route (its preview_routes row: its
// observation of the route on a live carrier), never the preview's readiness (ready_at): the host reports that
// only once every holder serves, after a retry, so one slow holder kept the others refusing visitors (india/anvit
// 2026-12-17 02:40Z, ~6 s behind us-west-1). ngrok and cloudflared serve a name as soon as the agent's
// registration on that edge completes (ngrok-go internal/tunnel/client/session.go, cloudflared connection/control.go).
// A public preview whose owner saved a list of viewers (browser_viewer_policies) gets no public decision: the edge serves it only on
// a signed-in viewer's browser decision (controlplane.listedPublicPreviews). Its accounting binding reuses the same retained ledger
// as durable public routes and restricted browser ingress.
const publicPreviewIngressSQL = `
SELECT m.environment_id,p.account_id,a.tunnel_id,a.route_generation,a.route_id,a.route_generation,a.host_id,m.installation_generation,
 publication.hostname,p.target_scheme,p.target_address,a.edge_node_id,a.edge_process_epoch,a.connector_id,a.connector_session_id,
 a.process_generation,a.config_generation,a.route_generation,p.id,coalesce(p.owner_team_id,''),
 LEAST($3::timestamptz+interval '10 seconds',a.expires_at,p.lease_deadline,p.user_deadline,identity.expires_at,n.registry_expires_at,n.last_heartbeat_at+interval '15 seconds')
FROM (SELECT preview_id,account_id,tunnel_id,route_generation,route_id,host_id,edge_node_id,edge_process_epoch,connector_id,
 connector_session_id,process_generation,config_generation,operation_id,lease_generation,expires_at,
 machine_identity_public_key FROM preview_routes
 UNION ALL ` + handoverPreviewRoutesSQL + `) a
JOIN preview_leases p ON p.id=a.preview_id AND p.account_id=a.account_id
JOIN users owner ON owner.id=p.account_id AND owner.status='active'
JOIN user_machines m ON m.id=a.host_id AND m.id=p.owner_machine_id AND m.user_id=p.account_id
JOIN control_environments env ON env.id=m.environment_id AND env.owner_user_id=p.account_id AND env.desired_state='active' AND env.revoked_at IS NULL
JOIN machine_control_sessions identity ON identity.machine_id=m.id AND identity.installation_generation=m.installation_generation
JOIN control_tunnel_nodes n ON n.id=a.edge_node_id AND n.process_epoch=a.edge_process_epoch
JOIN LATERAL (
 SELECT substring(p.endpoint from 9) hostname WHERE paperboat.workspace_edge_mode(p.account_id,p.owner_team_id)='managed-only'
 UNION ALL
 SELECT d.hostname FROM preview_domains d WHERE d.preview_id=p.id AND d.account_id=p.account_id
 AND d.deleted_at IS NULL AND EXISTS(SELECT 1 FROM paperboat.workspace_domains wd WHERE wd.id=d.workspace_domain_id AND wd.ownership_state='verified') AND d.conflict_state='clear'
 AND d.certificate_state='ready' AND d.certificate_reference IS NOT NULL AND d.preview_generation=p.generation
) publication ON true
WHERE a.edge_node_id=$1 AND a.edge_process_epoch=$2
 AND p.access_mode=$4
 AND ($4::text<>'public' OR NOT EXISTS(SELECT 1 FROM browser_viewer_policies v WHERE v.resource_kind='preview' AND v.resource_id=p.id AND v.owner_account_id=p.account_id AND v.audience<>'public')) AND ($5::text='' OR p.id=$5) AND ($6::text='' OR a.route_id=$6) AND ($7::text='' OR publication.hostname=$7) AND ($8::text='' OR a.operation_id=$8) AND ($9::bigint=0 OR a.lease_generation=$9) AND p.terminal_state='active' AND p.lease_deadline>$3 AND (p.user_deadline IS NULL OR p.user_deadline>$3)
 AND a.lease_generation>0 AND a.lease_generation<=p.generation AND a.expires_at>$3
 AND m.deleted_at IS NULL AND m.revoked_at IS NULL AND m.seat_state='occupied' AND m.state NOT IN ('pending','revoked','deleted')
 AND m.public_identity_key=a.machine_identity_public_key AND identity.issued_at<=$3 AND identity.expires_at>$3
 AND (p.owner_team_id IS NULL OR (paperboat.team_paid_entitled(p.owner_team_id) AND paperboat.workspace_preview_management_allowed(p.account_id,p.owner_team_id,p.id)))
 AND ((n.state='ready' AND n.ready) OR (n.state='draining' AND n.drain_deadline>$3)) AND n.roles @> ARRAY['edge']::text[] AND n.registry_expires_at>$3
 AND n.last_heartbeat_at>$3::timestamptz-interval '15 seconds' AND (n.drain_deadline IS NULL OR n.drain_deadline>$3)
 AND paperboat.node_preview_eligible(n.id,p.account_id,p.id)
 ORDER BY p.id,publication.hostname`

// handoverPreviewRoutesSQL lists, during a worker handover's bounded overlap (migrations 227, 228), the
// replaced carrier of a preview's assignment and the new carrier before the edge has observed the route on it:
// the edge keeps the route on the old carrier until the new one serves it, so both stay authorized. The new
// carrier is authorized from its attach: the edge may hold the route on it before it reports the carrier up
// (Linux test VM vm1-1a6479a4-124638: 8 s of denials there).
// (make-before-break; Teleport keeps every agent connection of a node, lib/reversetunnel/local_cluster.go).
// Columns as preview_routes; preview_routes itself lists the new carrier once observed.
const handoverPreviewRoutesSQL = `SELECT p.id,p.account_id,COALESCE(c.admission->'binding'->>'tunnel_id',''),r.revision,x.route_id,
 p.owner_machine_id,x.edge_node_id,x.edge_process_epoch,COALESCE(c.admission->'binding'->>'connector_id',''),c.session_id,
 c.process_generation,COALESCE((c.admission->'binding'->>'config_generation')::bigint,0),x.route_id,1::bigint,
 c.expires_at,ra.public_identity_key
FROM endpoint_edge_assignments x
JOIN endpoint_routes r ON r.id=x.route_id
JOIN endpoints e ON e.id=x.endpoint_id AND e.kind='preview' AND e.desired_state='active'
JOIN preview_leases p ON p.id=e.preview_lease_id
JOIN runtime_carrier_attachments ra ON ra.machine_id=e.agent_machine_id AND ra.edge_node_id=x.edge_node_id
 AND ra.edge_process_epoch=x.edge_process_epoch AND ra.previous_until>now() AND ra.previous_admission->'binding'->>'session_id'=x.previous_carrier_session_id
JOIN control_tunnel_nodes n ON n.id=x.edge_node_id AND n.process_epoch=x.edge_process_epoch AND n.last_heartbeat_at>now()-interval '30 seconds'
CROSS JOIN LATERAL (
 SELECT ra.previous_admission AS admission,x.previous_carrier_session_id AS session_id,
  (ra.previous_admission->'binding'->>'process_generation')::bigint AS process_generation,ra.previous_until AS expires_at
 UNION ALL
 SELECT ra.admission,ra.session_id,ra.worker_generation,ra.expires_at WHERE ra.session_id=x.carrier_session_id AND NOT x.observed_ready
) c
WHERE x.desired='active' AND EXISTS(SELECT 1 FROM user_machines m WHERE m.id=e.agent_machine_id AND m.revoked_at IS NULL AND m.deleted_at IS NULL)`

func (s SQLIngressSource) publicPreviews(ctx context.Context, node, epoch string) ([]wire.IngressDecision, error) {
	return s.projectPreviews(ctx, node, epoch, nil)
}

// RestrictedPreview is called only after independently verifying the native grant.
func (s SQLIngressSource) RestrictedPreview(ctx context.Context, node, epoch string, evidence wire.PrivateAccessOpen) (wire.IngressDecision, error) {
	if evidence.Validate(time.Time{}) != nil || evidence.Request.ResourceKind != "preview" || evidence.Request.Protocol != "http" || evidence.Request.AssignmentGeneration != evidence.Request.SessionGeneration {
		return wire.IngressDecision{}, wire.ErrIngressDenied
	}
	out, err := s.projectPreviews(ctx, node, epoch, &evidence)
	if err != nil {
		return wire.IngressDecision{}, err
	}
	if len(out) != 1 {
		return wire.IngressDecision{}, wire.ErrIngressDenied
	}
	return out[0], nil
}

func (s SQLIngressSource) projectPreviews(ctx context.Context, node, epoch string, evidence *wire.PrivateAccessOpen) (decisions []wire.IngressDecision, resultErr error) {
	now := time.Now().UTC()
	audience, publication, route, host, operation := "public", "", "", "", ""
	var lease uint64
	if evidence != nil {
		audience = "private"
		publication = evidence.Request.ResourceID
		route = evidence.Request.RouteID
		host = evidence.Request.Host
		operation = evidence.Request.OperationID
		lease = evidence.Request.SessionGeneration
	}
	rows, finish, err := queryInWrittenJoinOrder(ctx, s.DB.SQL(), publicPreviewIngressSQL, node, epoch, now, audience, publication, route, host, operation, lease)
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
			resultErr = errors.Join(resultErr, fmt.Errorf("close preview ingress rows: %w", closeErr))
		}
	}()
	out := []wire.IngressDecision{}
	teams := []string{}
	for rows.Next() {
		var d wire.IngressDecision
		var team string
		b := &d.Binding
		if err := rows.Scan(&b.EnvironmentID, &b.AccountID, &b.TunnelID, &b.ResourceGeneration, &b.RouteID, &b.RouteGeneration, &b.HostID, &b.InstallationGeneration, &b.Hostname, &b.OriginScheme, &b.OriginAddress, &d.EdgeNodeID, &d.EdgeProcessEpoch, &d.ConnectorID, &d.SessionID, &d.ProcessGeneration, &d.ConfigGeneration, &d.AssignmentGeneration, &b.PublicationID, &team, &d.ExpiresAt); err != nil {
			return nil, err
		}
		// In a worker handover's overlap the preview is projected on both carriers; a native stream names the one it
		// rides, and the other carrier's row is not its decision (it failed validation and refused the stream).
		if evidence != nil && d.SessionID != evidence.Request.CarrierSessionID {
			continue
		}
		b.Lifecycle = wire.TunnelEphemeral
		b.Audience = audience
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
				if err = s.rowFailed(ctx, "preview_origin", b.RouteID, b.Hostname, wire.ErrIngressDenied); err != nil {
					return nil, err
				}
				continue
			}
			if host == "localhost" {
				host = "127.0.0.1"
			}
			b.OriginAddress = net.JoinHostPort(host, port)
		}
		d.PolicyGeneration = b.ResourceGeneration
		d.Action = "view"
		d.IssuedAt = now
		d.DecisionID = "decision_" + uuid.NewString()
		if evidence != nil {
			q := evidence.Request
			d.NativeAuthorization = evidence
			d.AssignmentGeneration = q.AssignmentGeneration
			d.PrincipalID = q.MachineID
			d.GrantID = q.Nonce
			d.GrantGeneration = q.InstallationGeneration
			if q.ExpiresAt.Before(d.ExpiresAt) {
				d.ExpiresAt = q.ExpiresAt
			}
		}
		if err := d.Validate(now); err != nil {
			if err = s.rowFailed(ctx, "preview_projection", b.RouteID, b.Hostname, err); err != nil {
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
		closeErr = fmt.Errorf("close preview ingress rows: %w", closeErr)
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
			if err = s.rowFailed(ctx, "preview_accounting", b.RouteID, b.Hostname, err); err != nil {
				return nil, err
			}
			continue
		}
		admittedRoute(ctx, b.RouteID)
		admitted = append(admitted, d)
	}
	return admitted, nil
}
