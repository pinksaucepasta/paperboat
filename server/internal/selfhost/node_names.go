package selfhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/edgeset"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// NodeNames publishes each of Paperboat's own (global) nodes' DNS name (NodeName): an A record for the address it was
// claimed at and an AAAA record for the IPv6 it reported once that answered as the same node; withdrawn on removal.
// A node that runs an edge also gets its carrier-tunnel name (carriertunnel.Host under RuntimeBaseDomain) with the
// same addresses and lifecycle; an explicit record beats the runtime wildcard, so the edge's runtime certificate covers it.
// Prior art: headscale publishes each node's MagicDNS name from its node list (hscontrol/mapper).
type NodeNames struct {
	DB     *db.DB
	Domain string
	// RuntimeBaseDomain is the edges' runtime_base_domain; "" publishes no tunnel names.
	RuntimeBaseDomain string
	Publisher         namePublisher
	// TunnelBaseDomain is the domain tunnels are named under; "" publishes no region names.
	TunnelBaseDomain string
	// TargetBaseDomain is the domain of the names of the workspaces' own edges, which customer DNS records point at.
	TargetBaseDomain string
	// LocalDomain is the local-access domain when it is under Domain: every name in it leads to the computer that asks. "" makes no record.
	LocalDomain string
	// PartNames are the names of the installation's own parts, published at the machine that runs each (installation_machines).
	PartNames map[installation.Part]string
	// Reserved are the labels of Paperboat's own names under Domain, which no node takes.
	Reserved []string
	// Served waits until the zone's own nameservers answer a published name (AuthoritativeServed); nil skips the wait.
	Served func(ctx context.Context, name string, addresses []string) error
}

type namePublisher interface {
	Publish(context.Context, tunnelcert.DesiredAddressPublication) error
	Reconcile(context.Context, tunnelcert.DesiredAddressPublication) error
}

const (
	nodeNameOwner   = "selfhost_node:"
	tunnelNameOwner = "selfhost_node_tunnel:" // + the first label of the node's NodeName, as nodeNameOwner
	partNameOwner   = "installation_part:"    // + the part
	regionNameOwner = "tunnel_region:"        // + the region's label in tunnel addresses, or a workspace's (own_workspace_label_v1)
	localNameOwner  = "local_access:"         // + "wildcard"
)

// TunnelHostSQL is the SQL expression for the carrier-tunnel name NodeNames published and DNS serves for the
// control_tunnel_nodes row aliased node, or empty when there is none: the node is no active global node, no active global
// edge runs on its host (NodeName), or the name is not served yet or withdrawn. A relay finds the name of the edge it
// shares its host with.
func TunnelHostSQL(node string) string {
	return `coalesce((SELECT d.hostname FROM paperboat.edge_dns_publications d WHERE d.owner_id='` + tunnelNameOwner + `'||split_part(` + node + `.endpoint_host,'.',1)
 AND d.state='verified' AND d.desired_addresses<>'[]'::jsonb
 AND EXISTS(SELECT 1 FROM paperboat.selfhost_installations i WHERE i.node_id=` + node + `.id AND i.state='active' AND i.scope_kind='global')
 AND EXISTS(SELECT 1 FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes e ON e.id=i.node_id
  WHERE i.state='active' AND i.scope_kind='global' AND i.capability='tunnel' AND e.endpoint_host=` + node + `.endpoint_host)
 ORDER BY d.hostname LIMIT 1),'')`
}

// NodeName is a global node's DNS name: its ID under the domain, for example europe-helsinki-1.example.test.
func (n *NodeNames) NodeName(id string) string { return id + "." + n.Domain }

// owns reports whether host is under the domain of the nodes for everyone, where no other node may have a name.
func (n *NodeNames) owns(host string) bool {
	return strings.HasSuffix("."+strings.ToLower(host), "."+n.Domain)
}

// ownName reports whether host is a name a node may have: NodeName of an ID that also makes a carrier-tunnel name, that a CA takes (no
// "--" in third place, which is for internationalized names) and that is none of Paperboat's own.
func (n *NodeNames) ownName(host string) bool {
	label, _ := strings.CutSuffix(host, "."+n.Domain)
	name, err := carriertunnel.Host(label, n.Domain)
	return err == nil && name == host && !slices.Contains(n.Reserved, label) && (len(label) < 4 || label[2:4] != "--")
}

func nodeNamePublication(host string, addresses []string, at time.Time) tunnelcert.DesiredAddressPublication {
	return tunnelcert.DesiredAddressPublication{Owner: nodeNameOwner + strings.SplitN(host, ".", 2)[0], Hostname: host, ResourceGeneration: 1,
		ReadinessVersion: "selfhost-pairing", ObservedAt: at.UTC(), ValidUntil: at.Add(10 * time.Minute), Addresses: addresses, IPv6ReachabilityVerified: true,
		AllowPrivate: true} // an address is only listed once it passed ingressIP, which refuses a private one of a node no admin added
}

// Sync publishes every name that is not at the provider as wanted (an address changed, a write failed), withdraws
// the names of removed nodes and deletes their rows once the withdrawal is verified. Run by the worker leader.
func (n *NodeNames) Sync(ctx context.Context) error {
	// A name whose withdrawal the provider confirmed (verified, no address, no provider record) and that no active node
	// holds is gone: its row is deleted, not kept as a tombstone. A node that takes the name again gets a fresh row.
	if _, err := n.DB.Pool().Exec(ctx, `DELETE FROM paperboat.edge_dns_publications p WHERE p.owner_id LIKE 'selfhost\_node:%'
AND p.state='verified' AND p.desired_addresses='[]'::jsonb AND p.provider_records='[]'::jsonb
AND NOT EXISTS(SELECT 1 FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes c ON c.id=i.node_id
 WHERE i.state='active' AND c.endpoint_host=p.hostname)`); err != nil {
		return err
	}
	// A name held by two nodes mid-reinstall is wanted as the newest one's, as Enroll published it; an unclaimed node
	// past the claim window (abandoned) never outranks a claimed one.
	rows, err := n.DB.Pool().Query(ctx, `WITH wanted AS (
 SELECT DISTINCT ON (n.endpoint_host) n.endpoint_host AS host,to_jsonb(i.endpoint_addresses) AS addresses FROM paperboat.selfhost_installations i
 JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id WHERE i.state='active' AND i.endpoint_addresses IS NOT NULL
 ORDER BY n.endpoint_host,(i.claim_complete OR i.created_at>=now()-`+claimWindowSQL+`) DESC,i.created_at DESC)
SELECT coalesce(w.host,p.hostname),coalesce(w.addresses,'[]'::jsonb) FROM wanted w
FULL JOIN (SELECT * FROM paperboat.edge_dns_publications WHERE owner_id LIKE 'selfhost\_node:%') p ON p.hostname=w.host
WHERE p.hostname IS NULL OR p.state<>'verified' OR p.desired_addresses<>coalesce(w.addresses,'[]'::jsonb)
ORDER BY p.updated_at NULLS FIRST LIMIT 16`)
	if err != nil {
		return err
	}
	defer rows.Close()
	wanted := map[string][]string{}
	for rows.Next() {
		var host string
		var raw []byte
		var addresses []string
		if err = rows.Scan(&host, &raw); err != nil {
			return err
		}
		if err = json.Unmarshal(raw, &addresses); err != nil {
			return err
		}
		wanted[host] = addresses
	}
	if err = rows.Err(); err != nil {
		return err
	}
	var errs error
	for host, addresses := range wanted {
		if err = n.Publisher.Reconcile(ctx, nodeNamePublication(host, addresses, time.Now())); err != nil && !tunnelcert.WaitingForDNS(err) {
			errs = errors.Join(errs, err)
		}
	}
	return errors.Join(errs, n.syncTunnelNames(ctx), n.syncRegionNames(ctx), n.syncPartNames(ctx), n.syncLocalNames(ctx))
}

// syncTunnelNames does what Sync does for the tunnel names: every node with an active global edge installation wants
// carriertunnel.Host(<its NodeName's first label>, RuntimeBaseDomain) at its NodeName's addresses; any other tunnel
// name is withdrawn, and deleted once the withdrawal is verified.
func (n *NodeNames) syncTunnelNames(ctx context.Context) error {
	if n.RuntimeBaseDomain == "" {
		return nil
	}
	rows, err := n.DB.Pool().Query(ctx, `SELECT DISTINCT ON (n.endpoint_host) n.endpoint_host,to_jsonb(i.endpoint_addresses) FROM paperboat.selfhost_installations i
 JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id WHERE i.state='active' AND i.scope_kind='global' AND i.capability='tunnel'
 AND i.endpoint_addresses IS NOT NULL ORDER BY n.endpoint_host,(i.claim_complete OR i.created_at>=now()-`+claimWindowSQL+`) DESC,i.created_at DESC`)
	if err != nil {
		return err
	}
	hosts, owners, addresses := []string{}, []string{}, []string{} // never NULL: hostname<>ALL(NULL) deletes nothing
	var errs error
	for rows.Next() {
		var node string
		var raw []byte
		if err = rows.Scan(&node, &raw); err != nil {
			rows.Close()
			return err
		}
		label := strings.SplitN(node, ".", 2)[0]
		host, hostErr := carriertunnel.Host(label, n.RuntimeBaseDomain)
		if hostErr != nil {
			errs = errors.Join(errs, fmt.Errorf("tunnel name of %s: %w", node, hostErr))
			continue
		}
		hosts, owners, addresses = append(hosts, host), append(owners, tunnelNameOwner+label), append(addresses, string(raw))
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	return errors.Join(errs, n.syncOwned(ctx, tunnelNameOwner, hosts, owners, addresses))
}

// syncRegionNames does the same for the regions TCP and UDP tunnels come in on: <region>.<TunnelBaseDomain> lists the serving
// edges of each of Paperboat's regions, and a name under TargetBaseDomain those of each region of a workspace's own edges, from the first edge that serves there.
// A down, draining or removed edge leaves; the last one stays listed, because without the record the wildcard above would answer
// with edges where the tunnel's number can be a stranger's. The name goes with the region, once
// nobody holds a number there any more. Run on every tick: nobody adds a record by hand.
func (n *NodeNames) syncRegionNames(ctx context.Context) error {
	if n.TunnelBaseDomain == "" || n.TargetBaseDomain == "" {
		return nil
	}
	rows, err := n.DB.Pool().Query(ctx, `WITH edges AS (
 SELECT replace(s.region,'_','-')||'.'||$1::text AS host,s.id AS node FROM `+edgeset.ServingNodes+` s
 UNION SELECT paperboat.tunnel_region_label_v1(p.scope_kind,p.scope_id,paperboat.node_region_v1(n.id,p.scope_kind,p.scope_id),true)||'.'||$3::text,n.id FROM paperboat.selfhost_pool_policies p
 JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids) AND i.state='active' AND i.scope_kind<>'global'
 JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
 WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND paperboat.selfhost_node_usable_v1(i.id,p.scope_kind,p.scope_id) AND n.state='ready' AND n.ready AND n.drain_deadline IS NULL
  AND n.last_heartbeat_at>now()-interval '15 seconds' AND n.public_ingress_verified_at IS NOT NULL AND n.public_ingress_failed_at IS NULL
), serving AS (
 SELECT e.host,to_jsonb((array_agg(DISTINCT a.ip COLLATE "C"))[1:$2::int]) AS addresses FROM edges e JOIN paperboat.control_tunnel_nodes n ON n.id=e.node
 CROSS JOIN LATERAL (VALUES (host(n.public_ingress_ipv4)),(host(n.public_ingress_ipv6))) a(ip) WHERE a.ip IS NOT NULL GROUP BY 1
), regions AS (
 SELECT replace(o.id,'_','-')||'.'||$1::text AS host FROM paperboat.operator_regions o
 UNION SELECT paperboat.tunnel_region_label_v1(p.scope_kind,p.scope_id,paperboat.node_region_v1(n.id,p.scope_kind,p.scope_id),true)||'.'||$3::text FROM paperboat.selfhost_pool_policies p
 JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids) AND i.state='active' AND i.scope_kind<>'global'
 JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND paperboat.selfhost_node_usable_v1(i.id,p.scope_kind,p.scope_id)
 -- a region somebody gave up, while one of its numbers is in use or held for its last owner: old addresses still name it
 UNION SELECT (CASE WHEN c.pool LIKE '%:%' THEN paperboat.tunnel_region_label_v1(split_part(c.pool,':',1),split_part(c.pool,':',2),split_part(c.pool,':',3),true)||'.'||$3::text
  ELSE replace(c.pool,'_','-')||'.'||$1::text END) FROM paperboat.tunnel_public_ports c WHERE c.pool<>'-' AND c.pool NOT LIKE '%:' AND c.pool NOT LIKE 'node:%')
SELECT r.host,coalesce(s.addresses,published.desired_addresses) FROM regions r LEFT JOIN serving s ON s.host=r.host
LEFT JOIN paperboat.edge_dns_publications published ON published.hostname=r.host AND published.owner_id LIKE 'tunnel\_region:%'
WHERE coalesce(s.addresses,published.desired_addresses) IS NOT NULL ORDER BY r.host`, n.TunnelBaseDomain, tunnelcert.MaxDesiredAddressRecords, n.TargetBaseDomain)
	if err != nil {
		return err
	}
	hosts, owners, addresses := []string{}, []string{}, []string{}
	for rows.Next() {
		var host string
		var raw []byte
		if err = rows.Scan(&host, &raw); err != nil {
			rows.Close()
			return err
		}
		label, _, _ := strings.Cut(host, ".")
		hosts, owners, addresses = append(hosts, host), append(owners, regionNameOwner+label), append(addresses, string(raw))
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	own, err := n.workspaceNames(ctx)
	if err != nil {
		return err
	}
	for _, name := range own {
		hosts, owners, addresses = append(hosts, name.label+"."+n.TargetBaseDomain), append(owners, regionNameOwner+name.label), append(addresses, name.addresses)
	}
	return n.syncOwned(ctx, regionNameOwner, hosts, owners, addresses)
}

type workspaceName struct{ label, addresses string }

// workspaceNames are the names of the workspaces with own edges, where their domains point, and what each answers now: every
// live edge of the workspace's region pair, or of its other regions while the pair has none, at most $2 addresses, one node of each
// region first. One that is down, draining or removed leaves at
// once; a new one enters as soon as it is linked to another edge, so that it can pass visitors on, or when no other could be listed.
// When none is live, the last addresses that are still the workspace's stay: without the record the wildcard above would send
// its visitors to Paperboat's edges.
// shortcut: a link to any edge counts, also to one of another workspace; name the peers in the heartbeat if a shared node ever enters early.
func (n *NodeNames) workspaceNames(ctx context.Context) ([]workspaceName, error) {
	rows, err := n.DB.Pool().Query(ctx, `WITH pool AS MATERIALIZED (
 SELECT m.scope_kind AS kind,m.scope_id AS id,n.id AS node,paperboat.node_region_v1(n.id,m.scope_kind,m.scope_id) AS region,a.ip,
  coalesce(d.desired_addresses ? a.ip,false) AS named,coalesce((n.observation->'forward'->>'links')::bigint,0)>0 AS linked,
  n.state='ready' AND n.ready AND n.drain_deadline IS NULL AND n.last_heartbeat_at>now()-interval '15 seconds' AND n.registry_expires_at>now()
   AND n.roles @> ARRAY['edge']::text[] AND n.public_ingress_verified_at IS NOT NULL AND n.public_ingress_failed_at IS NULL AS live
 FROM paperboat.own_edge_members_v1 m JOIN paperboat.control_tunnel_nodes n ON n.id=m.node_id
 CROSS JOIN LATERAL (VALUES (host(n.public_ingress_ipv4)),(host(n.public_ingress_ipv6))) a(ip)
 LEFT JOIN paperboat.edge_dns_publications d ON d.owner_id=$1||paperboat.own_workspace_label_v1(m.scope_kind,m.scope_id)
 WHERE a.ip IS NOT NULL
), live AS (
 SELECT kind,id,node,region,ip,bool_or(named OR linked) OVER (PARTITION BY kind,id,node) AS enters,bool_or(named OR linked) OVER (PARTITION BY kind,id) AS any_enters
 FROM (SELECT p.*,s.regions IS NULL OR p.region=ANY(s.regions) AS paired,bool_or(s.regions IS NULL OR p.region=ANY(s.regions)) OVER (PARTITION BY p.kind,p.id) AS any_paired
  FROM pool p LEFT JOIN paperboat.workspace_edge_sets s ON s.scope_kind=p.kind AND s.scope_id=p.id AND s.mode='self-hosted-only' WHERE p.live IS TRUE) p
 WHERE paired OR NOT any_paired
), ranked AS (
 SELECT kind,id,node,region,ip,row_number() OVER (PARTITION BY kind,id,region ORDER BY family(ip::inet),node) AS place FROM live WHERE enters OR NOT any_enters
), listed AS (
 SELECT kind,id,ip,row_number() OVER (PARTITION BY kind,id ORDER BY place,region,node) AS place FROM ranked
)
SELECT paperboat.own_workspace_label_v1(p.kind,p.id),coalesce(
 (SELECT to_jsonb(array_agg(DISTINCT l.ip COLLATE "C")) FROM listed l WHERE l.kind=p.kind AND l.id=p.id AND l.place<=$2),
 to_jsonb(array_agg(DISTINCT p.ip COLLATE "C") FILTER (WHERE p.named)))::text
FROM pool p GROUP BY p.kind,p.id ORDER BY 1`, regionNameOwner, tunnelcert.MaxDesiredAddressRecords)
	if err != nil {
		return nil, err
	}
	var names []workspaceName
	var name workspaceName
	var addresses *string
	_, err = pgx.ForEachRow(rows, []any{&name.label, &addresses}, func() error {
		if addresses != nil { // none was ever live: there is no name yet
			name.addresses = *addresses
			names = append(names, name)
		}
		return nil
	})
	return names, err
}

// syncPartNames does the same for the installation's own parts: a name follows its part to another machine and the machine to
// another address. A page that has just moved stays with the machine that had it until the new one serves it, and the server's machine
// gets it back when the other one is gone and it still runs the page.
func (n *NodeNames) syncPartNames(ctx context.Context) error {
	rows, err := n.DB.Pool().Query(ctx, `SELECT DISTINCT ON (p) p,m.address FROM paperboat.installation_machines m, unnest(m.parts) p
 WHERE m.address<>'' AND (p<>ALL(m.standby) OR 'server'=ANY(m.parts)) ORDER BY p,p=ANY(m.standby),m.machine_id`)
	if err != nil {
		return err
	}
	hosts, owners, addresses := []string{}, []string{}, []string{}
	var part, address string
	_, err = pgx.ForEachRow(rows, []any{&part, &address}, func() error {
		host := n.PartNames[installation.Part(part)]
		ip, parseErr := netip.ParseAddr(address)
		if host == "" || parseErr != nil { // a machine known by a name has its own DNS
			return nil
		}
		raw, err := json.Marshal([]string{ip.Unmap().String()})
		hosts, owners, addresses = append(hosts, host), append(owners, partNameOwner+part), append(addresses, string(raw))
		return err
	})
	if err != nil {
		return err
	}
	return n.syncOwned(ctx, partNameOwner, hosts, owners, addresses)
}

// syncLocalNames does the same for the wildcard of LocalDomain.
func (n *NodeNames) syncLocalNames(ctx context.Context) error {
	hosts, owners, addresses := []string{}, []string{}, []string{}
	if n.LocalDomain != "" {
		hosts, owners, addresses = []string{"*." + n.LocalDomain}, []string{localNameOwner + "wildcard"}, []string{`["` + tunnelcert.LocalGateway.String() + `"]`}
	}
	return n.syncOwned(ctx, localNameOwner, hosts, owners, addresses)
}

// syncOwned publishes hosts at their addresses (JSON lists) under their owner ids, which all start with prefix, and withdraws
// every other name of that prefix; a withdrawn one's row is deleted once the withdrawal is verified.
func (n *NodeNames) syncOwned(ctx context.Context, prefix string, hosts, owners, addresses []string) error {
	pattern := strings.ReplaceAll(prefix, "_", `\_`) + "%"
	if _, err := n.DB.Pool().Exec(ctx, `DELETE FROM paperboat.edge_dns_publications WHERE owner_id LIKE $2
AND state='verified' AND desired_addresses='[]'::jsonb AND provider_records='[]'::jsonb AND hostname<>ALL($1::text[])`, hosts, pattern); err != nil {
		return err
	}
	rows, err := n.DB.Pool().Query(ctx, `WITH w AS (SELECT * FROM unnest($1::text[],$2::text[],$3::jsonb[]) AS w(host,owner,addresses))
SELECT coalesce(w.host,p.hostname),coalesce(w.owner,p.owner_id),coalesce(w.addresses,'[]'::jsonb) FROM w
FULL JOIN (SELECT * FROM paperboat.edge_dns_publications WHERE owner_id LIKE $4) p ON p.hostname=w.host
WHERE p.hostname IS NULL OR p.state<>'verified' OR p.desired_addresses<>coalesce(w.addresses,'[]'::jsonb)
ORDER BY p.updated_at NULLS FIRST LIMIT 16`, hosts, owners, addresses, pattern)
	if err != nil {
		return err
	}
	var wanted []tunnelcert.DesiredAddressPublication
	for rows.Next() {
		var raw []byte
		d := nodeNamePublication("", nil, time.Now())
		if err = rows.Scan(&d.Hostname, &d.Owner, &raw); err == nil {
			err = json.Unmarshal(raw, &d.Addresses)
		}
		if err != nil {
			rows.Close()
			return err
		}
		wanted = append(wanted, d)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	var errs error
	for _, d := range wanted {
		if err = n.Publisher.Reconcile(ctx, d); err != nil && !tunnelcert.WaitingForDNS(err) {
			errs = errors.Join(errs, err)
		}
	}
	return errs
}

// nodeAddresses checks a global node before it is claimed and returns the records to publish for its name: the
// IPv4 it was claimed at (A), public or of a private network, once every required port answers on it, and the public IPv6 it reports (AAAA), optional,
// but when reported every port must answer on it too and it must answer as this same node. A global node must be
// installed with its NodeName as endpoint host. Nil for other scopes or without a DNS publisher.
func (s *Service) nodeAddresses(ctx context.Context, scope Scope, i Inspection, claimAddress, secret string, pin []byte) ([]string, []PortCheck, error) {
	if s.Names == nil || scope.Kind != "global" {
		return nil, nil, nil
	}
	if !s.Names.ownName(i.EndpointHost) {
		return nil, nil, ErrNodeName
	}
	dialed, err := netip.ParseAddrPort(claimAddress)
	if err != nil || !dialed.Addr().Unmap().Is4() || !s.ingressFor(scope.Kind)(dialed.Addr()) {
		return nil, nil, ErrNodeAddress
	}
	v4 := dialed.Addr().Unmap()
	// IPv6 is optional, so an unusable one is not an error, but the check says why it is ignored. Only a public address
	// is usable: a private one is often that of a container network, which nobody else reaches.
	v6, v6Note := netip.Addr{}, "none"
	if i.EndpointIPv6 != "" {
		a, perr := netip.ParseAddr(i.EndpointIPv6)
		switch {
		case perr != nil || !a.Is6():
			v6Note = "none (the reported address is not an IPv6 address)"
		case a.Is4In6() || !publicIngressIP(a):
			v6Note = "none (reported " + a.String() + " is not a public address)"
		default:
			v6 = a
		}
	}
	key, err := publicKey(i.InstallationKey)
	if err != nil {
		return nil, nil, ErrInvalid
	}
	var claimed bool
	if err = s.database.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.selfhost_installations WHERE state='active' AND installation_public_key=$1)`, []byte(key)).Scan(&claimed); err != nil {
		return nil, nil, err
	}
	// A node that already applied its claim (a retry, or a move to a new address) runs its services, which hold the
	// UDP ports and drop a probe they do not speak, so its UDP ports are not probed; every TCP port still is.
	checks := s.checkNodePorts(ctx, nodeRole(i), v4, v6, v6Note, claimed)
	if err = portCheckFailure(checks); err != nil {
		return nil, checks, err
	}
	addresses := []string{v4.String()}
	if v6.IsValid() {
		if !s.reachesNode(ctx, v6, secret, pin) {
			checks = append(checks, PortCheck{Protocol: "tcp", Port: edgeports.Claim, Family: "ipv6", Detail: "does not answer as this node; check that pbh listens on [::] (the default --claim-listen)"})
			return nil, checks, portCheckFailure(checks)
		}
		addresses = append(addresses, v6.String())
	}
	slices.Sort(addresses) // as edge_dns_publications stores them
	return addresses, checks, nil
}

// reachesNode reports whether the node with this identity answers its claim API at ip.
func (s *Service) reachesNode(ctx context.Context, ip netip.Addr, secret string, pin []byte) bool {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	address := net.JoinHostPort(ip.String(), strconv.Itoa(edgeports.Claim))
	dial := address
	if s.DialAddress != nil {
		var err error
		if dial, err = s.DialAddress(ctx, address); err != nil {
			return false
		}
	}
	transport := PinnedTransport(pin, dial)
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var answer Inspection
	nonce := randomToken(32)
	return requestNode(ctx, client, "https://"+address+"/v1/selfhost/inspect", secret, map[string]string{"nonce": nonce}, &answer) == nil && answer.Nonce == nonce
}
