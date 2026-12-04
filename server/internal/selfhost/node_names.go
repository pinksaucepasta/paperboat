package selfhost

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

// NodeNames publishes each of Paperboat's own (global) nodes' DNS name (NodeName): an A record for the address it was
// claimed at and an AAAA record for the IPv6 it reported once that answered as the same node; withdrawn on removal.
// Prior art: headscale publishes each node's MagicDNS name from its node list (hscontrol/mapper).
type NodeNames struct {
	DB        *db.DB
	Domain    string
	Publisher interface {
		Publish(context.Context, tunnelcert.DesiredAddressPublication) error
		Reconcile(context.Context, tunnelcert.DesiredAddressPublication) error
	}
}

const nodeNameOwner = "selfhost_node:"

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
	rows, err := n.DB.Pool().Query(ctx, `WITH wanted AS (
 SELECT DISTINCT n.endpoint_host AS host,to_jsonb(i.endpoint_addresses) AS addresses FROM paperboat.selfhost_installations i
 JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id WHERE i.state='active' AND i.endpoint_addresses IS NOT NULL)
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
	return errs
}

// nodeAddresses checks a global node before it is claimed and returns the records to publish for its name: the public
// IPv4 it was claimed at and the IPv6 it reports, once every required port answers on both and that IPv6 answers as
// this same node. A global node must be installed with its NodeName as endpoint host. Nil for other scopes or without a
// DNS publisher.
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
	v6, err := netip.ParseAddr(i.EndpointIPv6)
	if err != nil || !v6.Is6() || v6.Is4In6() || !s.ingressIP(v6) {
		v6 = netip.Addr{}
	}
	key, err := publicKey(i.InstallationKey)
	if err != nil {
		return nil, nil, ErrInvalid
	}
	var taken, claimed bool
	if err = s.database.SQL().QueryRowContext(ctx, `SELECT
 EXISTS(SELECT 1 FROM paperboat.selfhost_installations x JOIN paperboat.control_tunnel_nodes n ON n.id=x.node_id
  WHERE x.state='active' AND n.endpoint_host=$1 AND x.installation_public_key<>$2),
 EXISTS(SELECT 1 FROM paperboat.selfhost_installations WHERE state='active' AND installation_public_key=$2)`, i.EndpointHost, []byte(key)).Scan(&taken, &claimed); err != nil {
		return nil, nil, err
	}
	if taken {
		return nil, nil, ErrNodeNameTaken
	}
	// A retried claim of a node that already applied it: its services now hold the UDP ports and drop a probe they
	// do not speak, so only a node not yet live is port-checked. It keeps its IPv6 record only if that still answers.
	var checks []PortCheck
	if !claimed {
		checks = s.checkNodePorts(ctx, nodeRole(i), v4, v6)
		if err = portCheckFailure(checks); err != nil {
			return nil, checks, err
		}
	}
	addresses := []string{v4.String()}
	if v6.IsValid() && s.reachesNode(ctx, v6, secret, pin) {
		addresses = append(addresses, v6.String())
	} else if !claimed {
		checks = append(checks, PortCheck{Protocol: "tcp", Port: edgeports.Claim, Family: "ipv6", Detail: "does not answer as this node; check that pbh listens on [::] (the default --claim-listen)"})
		return nil, checks, portCheckFailure(checks)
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
