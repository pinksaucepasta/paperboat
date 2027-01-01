package tunnelv1

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	wire "github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

// HealthFacts are the live observations a tunnel's status explanation is built from. They are read
// when status is requested so a stopped host, an unready edge, a domain still waiting for DNS or an
// exhausted bandwidth allowance is named instead of everything collapsing into "pending".
type HealthFacts struct {
	// EdgeReady reports whether any edge node can currently accept tunnel traffic.
	EdgeReady bool
	// RegionDown names the region of the tunnel's public TCP and UDP ports while no edge of it serves, or is "".
	RegionDown string
	// NoRegion reports public TCP or UDP ports of a workspace on its own edges whose region has no edge left.
	NoRegion bool
	// AddressPending reports public TCP or UDP ports in a region of the workspace's own edges, none of which has a verified address yet.
	AddressPending bool
	// PendingDomains and PendingCertificates hold hostnames still waiting for DNS ownership
	// verification, or for their certificate once ownership is verified.
	PendingDomains      []string
	PendingCertificates []string
	// OriginReason is why the local app is unreachable (refused, timeout, unreachable, tls), or "".
	OriginReason string
	// OriginIsService reports that the unreachable route opens a published app or device, whose address nobody typed here.
	OriginIsService bool
	// UntrustedCertificate is the certificate behind reason tls, when the machine saw one nobody vouches for.
	UntrustedCertificate *UntrustedCertificate
	// UDPOverTCP reports a UDP route its machine serves over TCP, because UDP is blocked on that network.
	UDPOverTCP bool
	// BandwidthThrottled reports that the workspace used its fair-use bandwidth: its edge traffic is slowed, not stopped.
	BandwidthThrottled bool
	// HostConnected reports that the machine running the tunnel holds a live carrier to an edge.
	HostConnected bool
	// EngineServed reports that the endpoint engine serves the tunnel: an active tunnel endpoint
	// with an edge assignment observed ready.
	EngineServed bool
	// EdgeRefused counts requests and connections the tunnel's edges refused for flood protection
	// since EdgeRefusedSince (the start of the previous hour).
	EdgeRefused      int64
	EdgeRefusedSince time.Time
	// InsecureRemoteRoute names an active route that skips certificate checks to an origin that is
	// not on loopback, or is "".
	InsecureRemoteRoute string
}

// edgeRefusedSince is the start of the window the flood-protection count covers: the previous hour
// bucket and the current one (edge_refusals rows are hourly).
func edgeRefusedSince(now time.Time) time.Time { return now.UTC().Truncate(time.Hour).Add(-time.Hour) }

// healthFactsFreshness is how recent a heartbeat or edge observation must be to count as live.
const healthFactsFreshness = 15 * time.Second

// HealthFacts reads the live observations for one tunnel.
// A host is connected while an edge sees its carrier (ready); the attachment alone only says that it could dial. An edge
// process that is gone can no longer tell, so its rows count while the machine itself is online.
func (r *SQLRepository) HealthFacts(ctx context.Context, accountID, tunnelID string, now time.Time) (HealthFacts, error) {
	var facts HealthFacts
	fresh := now.Add(-healthFactsFreshness)
	err := r.db.Pool().QueryRow(ctx, `SELECT
 EXISTS(SELECT 1 FROM control_tunnel_nodes n WHERE n.state='ready' AND n.ready AND n.roles @> ARRAY['edge']::text[]
   AND n.registry_expires_at>$2 AND n.last_heartbeat_at>$3 AND n.drain_deadline IS NULL),
 coalesce((SELECT oh.code FROM tunnel_route_origin_health oh JOIN tunnel_routes r ON r.id=oh.route_id AND r.desired_state='active' AND r.deleted_at IS NULL
   WHERE oh.tunnel_id=$1 AND oh.state='unreachable' AND oh.observed_at>$2::timestamptz-($4::double precision*interval '1 second') ORDER BY oh.observed_at DESC LIMIT 1),''),
 EXISTS(SELECT 1 FROM tunnel_route_origin_health oh JOIN tunnel_routes r ON r.id=oh.route_id AND r.desired_state='active' AND r.deleted_at IS NULL
   WHERE oh.tunnel_id=$1 AND oh.code='udp_over_tcp' AND oh.observed_at>$2::timestamptz-($4::double precision*interval '1 second')),
 EXISTS(SELECT 1 FROM endpoints e JOIN endpoint_edge_assignments x ON x.endpoint_id=e.id
   WHERE e.tunnel_id=$1 AND e.desired_state='active' AND x.desired='active' AND x.observed_ready),
 EXISTS(SELECT 1 FROM endpoints e JOIN runtime_carrier_attachments ra ON ra.machine_id=e.agent_machine_id
   WHERE e.tunnel_id=$1 AND ra.drain_until IS NULL AND ra.expires_at>$2
   AND CASE WHEN EXISTS(SELECT 1 FROM control_tunnel_nodes n WHERE n.id=ra.edge_node_id AND n.process_epoch=ra.edge_process_epoch
     AND n.last_heartbeat_at>$3 AND n.registry_expires_at>$2) THEN ra.ready
    ELSE EXISTS(SELECT 1 FROM user_machines m WHERE m.id=ra.machine_id AND m.online) END),
 coalesce((SELECT sum(rf.refused) FROM edge_refusals rf WHERE rf.hour>=$5 AND EXISTS(SELECT 1 FROM endpoint_routes er
   JOIN endpoints e ON e.id=er.endpoint_id JOIN endpoint_edge_assignments x ON x.route_id=er.id
   WHERE e.tunnel_id=$1 AND er.hostname=rf.hostname AND x.edge_node_id=rf.edge_node_id)),0)`,
		tunnelID, now, fresh, OriginHealthMaxAge.Seconds(), edgeRefusedSince(now)).
		Scan(&facts.EdgeReady, &facts.OriginReason, &facts.UDPOverTCP, &facts.EngineServed, &facts.HostConnected, &facts.EdgeRefused)
	if err != nil {
		return HealthFacts{}, translate(err)
	}
	facts.EdgeRefusedSince = edgeRefusedSince(now)
	if facts.OriginReason != "" {
		var route, pin string
		err := r.db.Pool().QueryRow(ctx, `SELECT r.id,r.service_id IS NOT NULL,coalesce(oh.certificate_pin,'') FROM tunnel_route_origin_health oh
 JOIN tunnel_routes r ON r.id=oh.route_id AND r.desired_state='active' AND r.deleted_at IS NULL
 WHERE oh.tunnel_id=$1 AND oh.state='unreachable' AND oh.code=$2 ORDER BY oh.observed_at DESC LIMIT 1`, tunnelID, facts.OriginReason).Scan(&route, &facts.OriginIsService, &pin)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return HealthFacts{}, translate(err)
		}
		if pin != "" {
			facts.UntrustedCertificate = &UntrustedCertificate{RouteID: route, Pin: pin}
		}
	}
	if err := r.db.Pool().QueryRow(ctx, `SELECT CASE WHEN NOT e.online THEN e.name ELSE '' END,
 EXISTS(SELECT 1 FROM paperboat.tunnel_routes r WHERE r.tunnel_id=t.id AND r.protocol IN ('tcp','udp') AND r.deleted_at IS NULL)
  AND paperboat.workspace_edge_mode(t.account_id,t.owner_team_id)='self-hosted-only'
  AND NOT EXISTS(SELECT 1 FROM paperboat.own_tunnel_regions_v1(CASE WHEN t.owner_team_id IS NULL THEN 'account' ELSE 'team' END,coalesce(t.owner_team_id,t.account_id)) o WHERE o.id=e.id)
 ,coalesce(e.host='',false)
 FROM paperboat.tunnels t LEFT JOIN LATERAL paperboat.tunnel_entry_v1(t.id) e ON true WHERE t.id=$1`, tunnelID).Scan(&facts.RegionDown, &facts.NoRegion, &facts.AddressPending); err != nil {
		return HealthFacts{}, translate(err)
	}
	insecure, err := r.db.Pool().Query(ctx, `SELECT name, origin_address FROM tunnel_routes
 WHERE tunnel_id=$1 AND tls_verification='insecure' AND desired_state='active' AND deleted_at IS NULL ORDER BY name LIMIT 64`, tunnelID)
	if err != nil {
		return HealthFacts{}, translate(err)
	}
	for insecure.Next() {
		var name, address string
		if err := insecure.Scan(&name, &address); err != nil {
			insecure.Close()
			return HealthFacts{}, translate(err)
		}
		if facts.InsecureRemoteRoute == "" && !wire.OriginHostIsLoopback(address) {
			facts.InsecureRemoteRoute = name
		}
	}
	insecure.Close()
	if err := insecure.Err(); err != nil {
		return HealthFacts{}, translate(err)
	}
	rows, err := r.db.Pool().Query(ctx, `SELECT hostname, CASE WHEN EXISTS(SELECT 1 FROM paperboat.workspace_domains wd WHERE wd.id=workspace_domain_id AND wd.ownership_state='verified') THEN 'verified' ELSE 'failed' END, certificate_state, certificate_strategy FROM tunnel_domains
 WHERE account_id=$1 AND tunnel_id=$2 AND deleted_at IS NULL ORDER BY hostname LIMIT 64`, accountID, tunnelID)
	if err != nil {
		return HealthFacts{}, translate(err)
	}
	defer rows.Close()
	for rows.Next() {
		var hostname, ownership, certificate, strategy string
		if err := rows.Scan(&hostname, &ownership, &certificate, &strategy); err != nil {
			return HealthFacts{}, translate(err)
		}
		switch {
		case ownership != "verified":
			facts.PendingDomains = append(facts.PendingDomains, hostname)
		case strategy == "managed" && (certificate == "pending" || certificate == "issuing"):
			facts.PendingCertificates = append(facts.PendingCertificates, hostname)
		}
	}
	if err := rows.Err(); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return HealthFacts{}, translate(err)
	}
	return facts, nil
}

// connectorOffline: the machine that runs the tunnel is away.
const connectorOffline = "connector_offline"

// explainHealth refines a projected health view with live facts. It never makes a healthy tunnel
// look worse than the facts support, and it only replaces the generic "pending" and "not ready"
// explanations with the specific cause and what to do about it.
func explainHealth(view HealthView, facts HealthFacts) HealthView {
	switch view.OverallCode {
	case "tunnel_expired", "tunnel_deleted", "tunnel_paused", "custom_domain_required", serviceUnavailable:
		return view
	}
	set := func(code, summary, action string, retrying bool) HealthView {
		view.OverallCode, view.Summary, view.RepairAction, view.Retrying = code, summary, action, retrying
		return view
	}
	if facts.NoRegion {
		view.Dimensions.Edge = HealthDimension{Status: "down", Code: "region_down"}
		return set("region_down", "No edge of your own is left in this tunnel's region, so its TCP and UDP ports can't be reached.",
			"Add a node in that region under Network, Regions (or with `pbh`), or delete the tunnel and create it in another region.", false)
	}
	if facts.RegionDown != "" {
		view.Dimensions.Edge = HealthDimension{Status: "down", Code: "region_down"}
		return set("region_down", "The region "+facts.RegionDown+" is down, so this tunnel's TCP and UDP ports can't be reached.",
			"The tunnel comes back by itself, with the same port, when an edge of the region does. If the edge is your own, check that it is on and that its ports are open to the internet (`pbh doctor`).", true)
	}
	if facts.AddressPending {
		view.Dimensions.Edge = HealthDimension{Status: "unknown", Code: "address_pending"}
		return set("address_pending", "This tunnel's own-domain address is not ready yet.",
			"Check the workspace domain and its region DNS record on the Domains page.", true)
	}
	if facts.BandwidthThrottled {
		view.Dimensions.Access = HealthDimension{Status: "degraded", Code: "bandwidth_throttled"}
		return set("bandwidth_throttled", "Your workspace used its included traffic, so public traffic is reduced in speed. Nothing is cut off.",
			"Add bandwidth or change plan on the Billing page, or wait for the next billing period; full speed returns then.", false)
	}
	if view.OverallCode == "ready" && facts.InsecureRemoteRoute != "" {
		// Not a failure, but never silent: traffic to a remote origin can be intercepted unseen.
		view.Dimensions.Origin = HealthDimension{Status: "degraded", Code: "origin_tls_unverified"}
		view.RepairAction = "Route " + facts.InsecureRemoteRoute + " does not verify its origin's certificate, and the origin is not on this machine. Pin the certificate instead: `pb tunnel route update <tunnel> " + facts.InsecureRemoteRoute + " --tls-verification pinned`."
		return view
	}
	if view.OverallCode == "ready" && facts.UDPOverTCP {
		view.Dimensions.Edge = HealthDimension{Status: "degraded", Code: "udp_over_tcp"}
		view.Summary = "The tunnel works, but slower: UDP is blocked on the network of the machine that runs it, so its packets travel over TCP and wait for each other when one is lost."
		view.RepairAction = "Allow outgoing UDP on that network; the tunnel moves back to UDP by itself within minutes."
		return view
	}
	switch view.OverallCode {
	case "origin_unreachable":
		view.Dimensions.Origin = HealthDimension{Status: "down", Code: originCode(facts.OriginReason)}
		if facts.OriginReason == wire.OriginBlocked && facts.OriginIsService {
			return set("origin_unreachable", "The address of this app or device now leads to one that tunnels never open, such as the machine itself.",
				"Give the device its own address in Services in the console, or publish it by its IP address.", false)
		}
		if view.UntrustedCertificate = facts.UntrustedCertificate; facts.UntrustedCertificate != nil {
			return set("origin_unreachable", "The app's certificate can't be verified, as with most devices, which make their own. Nobody can open the tunnel until you trust it.",
				"Trust exactly this certificate in the console, or with `pb tunnel route update <tunnel> "+facts.UntrustedCertificate.RouteID+" --tls-verification pinned` on the machine that runs the tunnel.", true)
		}
		return set("origin_unreachable", originSummary(facts.OriginReason), originAction(facts.OriginReason), facts.OriginReason != wire.OriginBlocked)
	case "route_unavailable":
		view.Dimensions.Route = HealthDimension{Status: "down", Code: "route_rejected"}
		return set("route_unavailable", "The edge could not forward a tunnel route; its configuration was rejected or the origin address cannot be reached from the host.",
			"Run `pb tunnel route list` to review the route, fix its origin address, then update it with `pb tunnel route update`.", true)
	case "tunnel_pending", "pending":
	default:
		return view
	}
	switch {
	case !facts.EngineServed && !facts.HostConnected:
		view.Dimensions.Service = HealthDimension{Status: "down", Code: connectorOffline}
		return set(connectorOffline, "The Paperboat host that runs this tunnel is offline or its service is stopped.",
			"Make sure the machine is on and online (`pb ls`), then run `pb doctor` on it; the tunnel reconnects by itself.", true)
	case !facts.EdgeReady:
		view.Dimensions.Edge = HealthDimension{Status: "down", Code: "edge_unavailable"}
		return set("edge_unavailable", "The host is connected, but no Paperboat edge is ready to carry this tunnel's traffic.",
			"Nothing to change on your side. If this lasts more than a few minutes, run `pb tunnel doctor <tunnel>` and send the support reference.", true)
	case len(facts.PendingDomains) > 0:
		view.Dimensions.DNS = HealthDimension{Status: "down", Code: "dns_pending"}
		return set("dns_pending", "Waiting for DNS: "+facts.PendingDomains[0]+" is not verified yet.",
			"Add the DNS records shown by `pb domain show "+facts.PendingDomains[0]+"`, then run `pb domain verify "+facts.PendingDomains[0]+"`.", true)
	case len(facts.PendingCertificates) > 0:
		view.Dimensions.Certificate = HealthDimension{Status: "unknown", Code: "certificate_pending"}
		return set("certificate_pending", "The certificate for "+facts.PendingCertificates[0]+" is still being issued.",
			"Wait a few minutes; issuance starts once DNS is verified. `pb domain list` shows its state.", true)
	}
	return view
}

func originCode(reason string) string {
	switch reason {
	case "refused", "timeout", "unreachable", "tls", "redirect_loop", "certificate_changed", wire.OriginBlocked:
		return "origin_" + reason
	}
	return "origin_unreachable"
}

func originSummary(reason string) string {
	switch reason {
	case "refused":
		return "The tunnel is connected, but the local app refused the connection: nothing is listening on its port."
	case "timeout":
		return "The tunnel is connected, but the local app did not answer in time."
	case "unreachable":
		return "The tunnel is connected, but the host cannot reach the local app's address."
	case "tls":
		return "The tunnel is connected, but the local app's TLS certificate was not accepted."
	case "redirect_loop":
		return "The tunnel is connected, but the app redirects visitors to HTTPS on the address they already use, so browsers loop."
	case "certificate_changed":
		return "The tunnel is connected, but the app presents a different certificate from the one pinned for its route, so Paperboat refuses it."
	case wire.OriginBlocked:
		return "The route points at an address this tunnel does not open: it serves an app on its own machine, and never Paperboat's own port."
	}
	return "The tunnel is connected but its local app is not reachable."
}

func originAction(reason string) string {
	switch reason {
	case "refused":
		return "Start the app on the route's port (or fix the port with `pb tunnel route update`); the tunnel recovers within seconds."
	case "timeout":
		return "Check that the app is healthy and not blocked by a firewall, and that the device it runs on is on."
	case "unreachable":
		return "If the app is on another device, check that the device is on. Otherwise check the route's origin address with `pb tunnel route list <tunnel>`; it must be reachable from the host."
	case "tls":
		return "Trust the app's certificate (route TLS settings: custom CA) or use an http origin for this route."
	case "certificate_changed":
		return "If you replaced the app's certificate, re-pin it: `pb tunnel route update <tunnel> <route> --tls-verification pinned` shows the new one. If you did not, something is intercepting the connection."
	case wire.OriginBlocked:
		return "Point the route at your app's own address: `pb tunnel route update <tunnel> <route> --to http://localhost:3000`."
	case "redirect_loop":
		return "Point the route at the app's HTTPS port (`pb tunnel route update <tunnel> <route> --to https://localhost:443`) or turn off the app's own HTTP-to-HTTPS redirect."
	}
	return "The connector cannot reach the app behind this tunnel. Start it, then wait a few seconds."
}
