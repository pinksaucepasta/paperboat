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

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

// NodeNames publishes each of Paperboat's own (global) nodes' DNS name (NodeName): an A record for the address it was
// claimed at and an AAAA record for the IPv6 it reported once that answered as the same node; withdrawn on removal.
// A node that runs an edge also gets its carrier-tunnel name (carriertunnel.Host under RuntimeBaseDomain) with the
// same addresses and lifecycle; an explicit record beats the runtime wildcard, so the edge's runtime certificate covers it.
// Prior art: headscale publishes each node's MagicDNS name from its node list (hscontrol/mapper).
type NodeNames struct {
	DB     *db.DB
	Domain string
	// RuntimeBaseDomain is the edges' runtime_base_domain, in the Publisher's zone; "" publishes no tunnel names.
	RuntimeBaseDomain string
	Publisher         interface {
		Publish(context.Context, tunnelcert.DesiredAddressPublication) error
		Reconcile(context.Context, tunnelcert.DesiredAddressPublication) error
	}
	// Served waits until the zone's own nameservers answer a published name (AuthoritativeServed); nil skips the wait.
	Served func(ctx context.Context, name string, addresses []string) error
}

const (
	nodeNameOwner   = "selfhost_node:"
	tunnelNameOwner = "selfhost_node_tunnel:" // + the first label of the node's NodeName, as nodeNameOwner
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

// NodeName is a global node's DNS name: <region>-<label>.<domain>, for example europe-helsinki-1.example.test.
func (n *NodeNames) NodeName(region, label string) string {
	return region + "-" + label + "." + n.Domain
}

// ownName reports whether host is NodeName(region, label) for some label of lowercase letters, digits and dashes.
func (n *NodeNames) ownName(host, region string) bool {
	label, ok := strings.CutSuffix(host, "."+n.Domain)
	label, ok2 := strings.CutPrefix(label, region+"-")
	if !ok || !ok2 || label == "" || len(region)+1+len(label) > 63 || label[len(label)-1] == '-' {
		return false
	}
	for _, c := range label {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func nodeNamePublication(host string, addresses []string, at time.Time) tunnelcert.DesiredAddressPublication {
	return tunnelcert.DesiredAddressPublication{Owner: nodeNameOwner + strings.SplitN(host, ".", 2)[0], Hostname: host, ResourceGeneration: 1,
		ReadinessVersion: "selfhost-pairing", ObservedAt: at.UTC(), ValidUntil: at.Add(10 * time.Minute), Addresses: addresses, IPv6ReachabilityVerified: true}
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
	return errors.Join(errs, n.syncTunnelNames(ctx))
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
	if _, err = n.DB.Pool().Exec(ctx, `DELETE FROM paperboat.edge_dns_publications WHERE owner_id LIKE 'selfhost\_node\_tunnel:%'
AND state='verified' AND desired_addresses='[]'::jsonb AND provider_records='[]'::jsonb AND hostname<>ALL($1::text[])`, hosts); err != nil {
		return err
	}
	rows, err = n.DB.Pool().Query(ctx, `WITH w AS (SELECT * FROM unnest($1::text[],$2::text[],$3::jsonb[]) AS w(host,owner,addresses))
SELECT coalesce(w.host,p.hostname),coalesce(w.owner,p.owner_id),coalesce(w.addresses,'[]'::jsonb) FROM w
FULL JOIN (SELECT * FROM paperboat.edge_dns_publications WHERE owner_id LIKE 'selfhost\_node\_tunnel:%') p ON p.hostname=w.host
WHERE p.hostname IS NULL OR p.state<>'verified' OR p.desired_addresses<>coalesce(w.addresses,'[]'::jsonb)
ORDER BY p.updated_at NULLS FIRST LIMIT 16`, hosts, owners, addresses)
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
	for _, d := range wanted {
		if err = n.Publisher.Reconcile(ctx, d); err != nil && !tunnelcert.WaitingForDNS(err) {
			errs = errors.Join(errs, err)
		}
	}
	return errs
}

// nodeAddresses checks a global node before it is claimed and returns the records to publish for its name: the public
// IPv4 it was claimed at (A) once every required port answers on it, and the public IPv6 it reports (AAAA), optional,
// but when reported every port must answer on it too and it must answer as this same node. A global node must be
// installed with its NodeName as endpoint host. Nil for other scopes or without a DNS publisher.
func (s *Service) nodeAddresses(ctx context.Context, scope Scope, i Inspection, claimAddress, secret string, pin []byte) ([]string, []PortCheck, error) {
	if s.Names == nil || scope.Kind != "global" {
		return nil, nil, nil
	}
	for _, c := range i.Components {
		if !s.Names.ownName(i.EndpointHost, c.Region) {
			return nil, nil, ErrNodeName
		}
	}
	dialed, err := netip.ParseAddrPort(claimAddress)
	if err != nil || !dialed.Addr().Unmap().Is4() || !s.ingressIP(dialed.Addr()) {
		return nil, nil, ErrNodeAddress
	}
	v4 := dialed.Addr().Unmap()
	// IPv6 is optional, so an unusable one is not an error, but the check says why it is ignored. Only a public address
	// is usable, also with private ingress allowed: tunnelcert refuses a private AAAA when the name is published.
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
