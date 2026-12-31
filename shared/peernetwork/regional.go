package peernetwork

import (
	"encoding/base64"
	"net/netip"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"
	"github.com/pinksaucepasta/paperboat/shared/relaylimits"
)

// The signed regional candidate set: the relays one endpoint may use. The server builds it, the mint signs it, every
// CLI and daemon checks it with Check; per-node health (state, capacity, observations) is the client's selection,
// which skips a node, never the set.
const (
	RegionalCandidatesType     = "paperboat-regional-candidates+jwt"
	RegionalCandidatesSchema   = "paperboat.regional-candidates.v1"
	RegionalCandidatesAudience = "paperboat-regional-candidates"
	// MaxRegionalCandidates bounds the nodes one set names.
	MaxRegionalCandidates = 32
	// HostingManaged and HostingSelfHosted say who runs a relay; absent is managed. Unlimited file transfers may
	// use only self-hosted relays.
	HostingManaged    = "managed"
	HostingSelfHosted = "self_hosted"
)

// RegionalObservationMaxAge is how old a signed health or capacity observation may be, when the candidate set was
// signed, for its node to be selected. A set is the control plane's statement as of IssuedAt and stays usable until
// it expires (relaylimits.MaxGrantLifetime): with Paperboat unreachable no fresher statement arrives, and an
// endpoint that dropped its relay carrier (a restart, a network change) still has to open a new one through the
// last known relays (offline until revoked). Judged against the present, every relayed path ended 15 s into an outage.
// A relay that failed since is not selected by the next renewal, which only lists relays that heartbeat.
const RegionalObservationMaxAge = 15 * time.Second

// RegionalNode is one relay of a regional candidate set.
type RegionalNode struct {
	TLSSPKISHA256  string   `json:"tls_spki_sha256,omitempty"`
	NodeID         string   `json:"node_id"`
	NodeGeneration uint64   `json:"node_generation"`
	ProcessEpoch   string   `json:"process_epoch"`
	Region         string   `json:"region"`
	FailureDomain  string   `json:"failure_domain"`
	Roles          []string `json:"roles"`
	Transports     []string `json:"transports"`
	EndpointHost   string   `json:"endpoint_host"`
	// EndpointIPv4/IPv6 are the addresses the server verified the node answers at: dialed instead of a lookup of
	// EndpointHost, which TLS still verifies (Tailscale tailcfg.DERPNode IPv4/IPv6).
	EndpointIPv4       string `json:"endpoint_ipv4,omitempty"`
	EndpointIPv6       string `json:"endpoint_ipv6,omitempty"`
	EndpointTCPPort    uint16 `json:"endpoint_tcp_port"`
	EndpointQUICPort   uint16 `json:"endpoint_quic_port"`
	State              string `json:"state"`
	ObservedAt         int64  `json:"observed_at"`
	ExpiresAt          int64  `json:"expires_at"`
	CapacityObservedAt int64  `json:"capacity_observed_at"`
	DrainDeadline      *int64 `json:"drain_deadline,omitempty"`
	Hosting            string `json:"hosting,omitempty"`
	// TunnelURL is the HTTPS carrier tunnel (carriertunnel.URL, target relay) through the edge on this relay's node, for
	// networks whose TLS-inspecting firewall blocks QUIC and the pinned WSS; set only for a relay that shares its node
	// with an edge. The same pinned TLS runs inside it, so it adds no trust.
	TunnelURL string `json:"tunnel_url,omitempty"`
	// Partial: the relay carries only some of the endpoint's connections, those to machines of the teams that have it, so it is never
	// the endpoint's home relay, where every peer looks for it.
	Partial bool `json:"partial,omitempty"`
	// Keep: a team's logins look for the machine at this relay, so it stays connected to it beside its home.
	Keep bool `json:"keep,omitempty"`
}

// DialHost is what the node is dialed at: its verified IPv4, else its IPv6, else its name.
func (n RegionalNode) DialHost() string {
	if v4 := n.IPv4(); v4 != "" {
		return v4
	}
	if v6 := n.IPv6(); v6 != "" {
		return v6
	}
	return n.EndpointHost
}

// IPv4 and IPv6 are the verified addresses fit to dial, or "" so the name is looked up instead.
func (n RegionalNode) IPv4() string { return n.dialable(n.EndpointIPv4, true) }
func (n RegionalNode) IPv6() string { return n.dialable(n.EndpointIPv6, false) }

// dialable keeps a global unicast address of the field's family; a managed relay's must also be public.
func (n RegionalNode) dialable(raw string, v4 bool) string {
	a, err := netip.ParseAddr(raw)
	if err != nil || a.Zone() != "" || !a.IsGlobalUnicast() || a.Is4() != v4 || a.Is4In6() {
		return ""
	}
	if !n.SelfHosted() && (a.IsPrivate() || netip.MustParsePrefix("100.64.0.0/10").Contains(a)) {
		return ""
	}
	return a.String()
}

// SelfHosted reports whether the account runs this relay itself. A node that does not say is managed.
func (n RegionalNode) SelfHosted() bool { return n.Hosting == HostingSelfHosted }

// RegionalCandidates is a signed regional candidate set's claims.
type RegionalCandidates struct {
	Schema                  string         `json:"schema"`
	Issuer                  string         `json:"iss"`
	Audience                string         `json:"aud"`
	AccountID               string         `json:"account_id"`
	EndpointID              string         `json:"endpoint_id"`
	AuthorizationGeneration uint64         `json:"authorization_generation"`
	Generation              uint64         `json:"generation"`
	IssuedAt                int64          `json:"iat"`
	ExpiresAt               int64          `json:"exp"`
	Nodes                   []RegionalNode `json:"nodes"`
}

// Check applies every rule of a set that does not depend on who verifies it: clients after the signature, the mint
// before signing. Node health and endpoint eligibility are checked per node by the selector;
// an unhealthy node must not invalidate healthy alternatives. Expiry against now is the caller's.
func (c RegionalCandidates) Check(now time.Time) error {
	switch {
	case c.Schema != RegionalCandidatesSchema || c.Issuer == "" || c.Audience != RegionalCandidatesAudience || !ValidID(c.AccountID) || !ValidID(c.EndpointID):
		return invalid("regional candidates issuer")
	case c.Generation == 0 || c.Generation > MaxSafeInteger || c.AuthorizationGeneration == 0 || c.AuthorizationGeneration > MaxSafeInteger || c.IssuedAt <= 0 || c.IssuedAt > now.Add(MaxClockSkew).Unix() || c.ExpiresAt <= c.IssuedAt || c.ExpiresAt-c.IssuedAt > int64(relaylimits.MaxGrantLifetime/time.Second):
		return invalid("regional candidates lifetime")
	case len(c.Nodes) > MaxRegionalCandidates:
		return invalid("regional candidates count")
	}
	for _, n := range c.Nodes {
		if n.Hosting != "" && n.Hosting != HostingManaged && n.Hosting != HostingSelfHosted {
			return invalid("regional candidate hosting")
		}
		if n.TunnelURL != "" {
			if _, target, err := carriertunnel.ParseURL(n.TunnelURL); err != nil || target != carriertunnel.TargetRelay {
				return invalid("regional candidate tunnel")
			}
		}
		if n.TLSSPKISHA256 != "" {
			pin, err := base64url.Decode(n.TLSSPKISHA256)
			if err != nil || len(pin) != 32 || base64.RawURLEncoding.EncodeToString(pin) != n.TLSSPKISHA256 {
				return invalid("regional candidate pin")
			}
		}
	}
	return nil
}
