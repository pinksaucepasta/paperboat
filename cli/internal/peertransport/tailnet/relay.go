package tailnet

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"net/netip"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/mesh"
	"github.com/pinksaucepasta/paperboat/relay/derpquic"
	"github.com/pinksaucepasta/paperboat/relay/nodetls"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"

	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=authorized-derp-carrier
	"tailscale.com/tailcfg"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=authorized-derp-carrier
	"tailscale.com/types/key"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=authorized-derp-carrier
	"tailscale.com/wgengine/magicsock"
)

type relayAuthority struct {
	mu     sync.Mutex
	tokens map[string]string
	grants map[string]peernetwork.RelayGrant
	// restored grants came from this machine's store (restoreRelays) and were accepted without their signing key, as
	// the restored configuration is; the key arrives with the first answer. Guarded by mu.
	restored bool
	// retained is the previous grant set, still presented to the relay while a configuration that only withdrew peers
	// is within its withdrawal grace (withdrawal.go): the narrowed grant would make the relay drop the withdrawn pair at
	// once and eat the closes of its sessions, which the grace keeps the path open for. Cleared when the last withdrawn
	// peer is cut. Guarded by mu.
	retained     *retainedRelayGrants
	config       *tls.Config
	node         RegionalNode
	factory      magicsock.DERPCarrierFactory
	peerNodes    []*tailcfg.Node
	controlPeers []key.NodePublic
	nodes        map[tailcfg.DERPRegionID]RegionalNode
	home         tailcfg.DERPRegionID // the last home relay reported (reportedHomeLocked)
	// listed is the last relay each region was listed with. magicsock builds a region's carrier lazily and keeps
	// it while the region is unchanged, so a carrier built while its relay was momentarily missing from nodes
	// took an empty relay (no address, no pin) for good (a test Mac 2026-11-05). Written by setRelayNodesLocked.
	listed          map[tailcfg.DERPRegionID]RegionalNode
	usagePeers      map[key.NodePublic]*relayUsageObservation
	generationUsage map[[32]byte]map[key.NodePublic]*relayUsageObservation
	// hostedData holds one channel per peer that is closed by the next WireGuard data crossing a
	// relay that is not self-hosted (PathEligibility).
	hostedData map[key.NodePublic]chan struct{}
	recovery   *regionalRecovery
	probes     homeProbes // this machine's own relay latency probes and its preferred (home) relay (home_relay.go)
	// regionalRecoveryConfigured distinguishes dynamic regional recovery from
	// the single fixed-node mode when a stopped worker has been detached.
	regionalRecoveryConfigured bool
}

// ApplyRelayGrants consumes only signed grants from the same network refresh.
// Invalid or absent grants remove cached relay authority; they cannot extend a lease. A grant relays would refuse
// is left out and the others apply; when none applies it returns ErrAuthority.
func (a *Authority) ApplyRelayGrants(ctx context.Context, tokens []string) error {
	return a.applyRelayGrants(ctx, tokens, false)
}

// applyRelayGrants installs relay grants; restored grants were persisted with the restored configuration
// (relay_restore.go) and skip only the signature check, which they passed when they arrived.
func (a *Authority) applyRelayGrants(ctx context.Context, tokens []string, restored bool) (resultErr error) {
	a.mu.Lock()
	if a.current == nil || !a.usableLocked() {
		a.mu.Unlock()
		return ErrAuthority
	}
	cfg := *a.current
	regional := a.regional
	a.mu.Unlock()
	next := map[string]string{}
	grants := map[string]peernetwork.RelayGrant{}
	controlSet := map[key.NodePublic]bool{}
	defer func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.current == nil || a.current.Generation != cfg.Generation {
			next = nil
			grants = nil
			resultErr = ErrStaleAuthority
		}
		a.relay.mu.Lock()
		removed, added := relayGrantDiff(a.relay.grants, grants)
		moved := relaysMoved(a.relay.grants, grants)
		if added {
			a.relay.retained = nil // a grant that adds a pair is never held back
		} else if removed && len(a.withdrawing) > 0 && a.relay.retained == nil {
			a.relay.retained = &retainedRelayGrants{tokens: a.relay.tokens, grants: a.relay.grants}
		}
		a.relay.tokens = next
		a.relay.grants = grants
		a.relay.restored = restored
		a.relay.controlPeers = a.relay.controlPeers[:0]
		for peer := range controlSet {
			a.relay.controlPeers = append(a.relay.controlPeers, peer)
		}
		controlPeers := append([]key.NodePublic(nil), a.relay.controlPeers...)
		if recovery := a.relay.recovery; recovery != nil && resultErr == nil && moved {
			recovery.relaysMoved()
		}
		if recovery := a.relay.recovery; recovery != nil && resultErr == nil {
			// Tailscale re-STUNs at once on a DERP map update; do not wait out the probe delay. A parked listener
			// wakes too, once per refresh, and looks (locally) whether it still holds a relay connection.
			select {
			case recovery.grantWake <- struct{}{}:
			default:
			}
		}
		a.relay.mu.Unlock()
		a.notifyScopeChangesLocked()
		if a.server != nil {
			_ = a.server.server.SetRelayControlPeers(controlPeers)
		}
		if a.clientEngine != nil {
			_ = a.clientEngine.SetRelayControlPeers(controlPeers)
		}
	}()
	if len(tokens) > peernetwork.MaxRegionalCandidates*peernetwork.MaxGrantParts || regional == nil {
		return ErrRegionalAuthority
	}
	nodes, _, err := eligible(regional, "relay", "derp_quic", nil, serverclock.Now())
	if err != nil {
		return err
	}
	// A grant that does not verify makes only its relay unusable, with every part of that relay's grant; the
	// other relays still apply (Tailscale fails a DERP region, never the whole map: wgengine/magicsock/derp.go).
	refused := map[string]bool{}
	control := map[string][]key.NodePublic{}
	for _, token := range tokens {
		g, peers, err := a.verifyRelayGrant(ctx, token, cfg, nodes, restored)
		earlier, chunk := grants[g.NodeID], next[g.NodeID] != ""
		if err == nil && chunk && (len(strings.Split(next[g.NodeID], "\n")) >= derpquic.MaxGrantParts || earlier.ExpiresAt != g.ExpiresAt || earlier.IssuedAt != g.IssuedAt) {
			err = ErrAuthority // the parts of one grant share one issue and one expiry, within the relay's bound
		}
		if err == nil && chunk && repeatsMembership(earlier.Memberships, g.Memberships) {
			err = ErrAuthority // a membership is named once across the parts of one grant
		}
		if err != nil {
			diagnosticlog.TryWarn("a relay grant that does not verify is not used; the other relays still apply", "node", g.NodeID, "error", err)
			refused[g.NodeID] = true
			continue
		}
		control[g.NodeID] = append(control[g.NodeID], peers...)
		if chunk {
			merged := earlier
			merged.Memberships = append(append([]derpquic.Scope(nil), earlier.Memberships...), g.Memberships...)
			if merged.PeerRelay == nil {
				merged.PeerRelay = g.PeerRelay
			}
			next[g.NodeID] += "\n" + token
			grants[g.NodeID] = merged
			continue
		}
		next[g.NodeID] = token
		grants[g.NodeID] = g
	}
	for node := range refused {
		delete(next, node)
		delete(grants, node)
	}
	for node, peers := range control {
		if !refused[node] {
			for _, peer := range peers {
				controlSet[peer] = true
			}
		}
	}
	if len(tokens) > 0 && len(grants) == 0 {
		return ErrAuthority // every grant was refused; the empty set is still installed
	}
	return nil
}

// verifyRelayGrant checks one grant part exactly: its signature, every claim against this configuration and the
// relay it names, and the relay's own rules. It returns the grant (its NodeID set once the body decodes, so a
// failure names its relay) and the relay-control peers the grant makes.
func (a *Authority) verifyRelayGrant(ctx context.Context, token string, cfg NetworkConfiguration, nodes []RegionalNode, restored bool) (peernetwork.RelayGrant, []key.NodePublic, error) {
	var g peernetwork.RelayGrant
	parts := strings.Split(token, ".")
	if len(parts) != 3 || len(token) > MaxConfigurationBytes {
		return g, nil, ErrAuthority
	}
	header, err := base64url.Decode(parts[0])
	var h struct {
		KeyID string `json:"kid"`
	}
	if err != nil || json.Unmarshal(header, &h) != nil {
		return g, nil, ErrAuthority
	}
	body, err := base64url.Decode(parts[1])
	if err != nil || peernetwork.DecodeSigned(body, &g) != nil {
		return peernetwork.RelayGrant{}, nil, ErrAuthority
	}
	var node *RegionalNode
	for i := range nodes {
		if nodes[i].NodeID == g.NodeID {
			node = &nodes[i]
			break
		}
	}
	if node == nil {
		return g, nil, ErrRegionalAuthority
	}
	if !restored {
		pub, found, err := a.options.Keys.Lookup(ctx, h.KeyID)
		if err != nil || !found {
			return g, nil, ErrAuthority
		}
		// The real certificate is required when configuring the carrier. Before that,
		// verify the signature and all claims here, then compare its signed fingerprint
		// with the already approved local binding.
		if len(pub) != 32 || !ed25519.Verify(pub, []byte(parts[0]+"."+parts[1]), mustDecodeRelaySignature(parts[2])) {
			return g, nil, ErrAuthority
		}
	}
	if h.KeyID == "" {
		return g, nil, ErrAuthority
	}
	var fullHeader struct {
		Algorithm string `json:"alg"`
		Type      string `json:"typ"`
		KeyID     string `json:"kid"`
	}
	g.DropUnknownScopes()
	if peernetwork.DecodeSigned(header, &fullHeader) != nil || fullHeader.Algorithm != "EdDSA" || fullHeader.Type != peernetwork.RelayGrantType || g.Issuer != a.options.Issuer || g.AccountID != cfg.Self.AccountID || g.EndpointID != cfg.Self.EndpointID || g.WireGuardPublicKey != cfg.Self.WireGuardPublicKey || g.CertificateFingerprint != cfg.Self.QUICCertificateFingerprint || g.QUICPublicKey != cfg.Self.QUICPublicKey || g.Generation != cfg.Generation || g.NodeGeneration != node.NodeGeneration || g.ProcessEpoch != node.ProcessEpoch || g.ExpiresAt <= serverclock.Now().Unix() {
		return g, nil, ErrAuthority
	}
	if err := g.Check(serverclock.Now()); err != nil {
		return g, nil, err // relays would refuse it
	}
	// A grant names no peers: each membership must be a scope this configuration gives the endpoint (same
	// resource and direction), and its account mesh membership makes every configured peer of the account a
	// relay-control peer, as the relay itself decides (derpquic membership.go).
	if !membershipsConfigured(g.Memberships, grantMembershipSet(cfg, g.ExpiresAt)) {
		return g, nil, ErrAuthority
	}
	return g, meshControlPeers(g, cfg), nil
}

// meshControlPeers are the relay-control peers a membership grant makes: with the account mesh membership, every
// configured peer of the endpoint's own account, as the relay itself decides (derpquic membership.go networkMember).
func meshControlPeers(g peernetwork.RelayGrant, cfg NetworkConfiguration) []key.NodePublic {
	if !slices.ContainsFunc(g.Memberships, func(m derpquic.Scope) bool { return m.ResourceKind == "machine_network" }) {
		return nil
	}
	var control []key.NodePublic
	for _, p := range cfg.Peers {
		if peer, err := publicKey(p.Identity.WireGuardPublicKey); err == nil && p.Identity.AccountID == cfg.Self.AccountID {
			control = append(control, peer)
		}
	}
	return control
}

func mustDecodeRelaySignature(s string) []byte {
	b, _ := base64url.Decode(s)
	return b
}

// ConfigureRelay is the single-candidate form of ConfigureRegionalRelays.
func (a *Authority) ConfigureRelay(nodeID string, config *tls.Config) (*tailcfg.DERPRegion, error) {
	regions, err := a.configureRegionalRelays(config, nodeID)
	if err != nil {
		return nil, err
	}
	return regions[0], nil
}

// RelayRegion is a regional relay as ConfigureRegionalRelays returns it and Listen takes it, so callers outside
// peertransport need no Tailscale import.
type RelayRegion = tailcfg.DERPRegion

// ConfigureRegionalRelays installs only verified relay candidates. The factory
// resolves each magicsock region independently; it never recreates an endpoint
// engine or selects native DERP/TCP. Call before opening the endpoint engine.
func (a *Authority) ConfigureRegionalRelays(config *tls.Config) ([]*RelayRegion, error) {
	return a.configureRegionalRelays(config, "")
}
func regionalID(node string) tailcfg.DERPRegionID {
	digest := sha256.Sum256([]byte(node))
	return tailcfg.DERPRegionID(1 + uint32(binary.BigEndian.Uint16(digest[:2]))%65535)
}
func regionForNode(node RegionalNode) *tailcfg.DERPRegion {
	id := regionalID(node.NodeID)
	stun := int(node.EndpointTCPPort)
	if stun == 0 {
		stun = -1 // in tailcfg 0 means 3478; a node without a port has no STUN
	}
	return &tailcfg.DERPRegion{RegionID: id, RegionCode: node.Region, RegionName: fmt.Sprintf("%s/%d/%s", node.NodeID, node.NodeGeneration, node.ProcessEpoch), Nodes: []*tailcfg.DERPNode{{Name: node.NodeID, RegionID: id, HostName: node.EndpointHost, IPv4: node.IPv4(), IPv6: node.IPv6(), DERPPort: int(node.EndpointQUICPort), STUNPort: stun}}}
}
func (a *Authority) configureRegionalRelays(config *tls.Config, only string) ([]*tailcfg.DERPRegion, error) {
	if config == nil || len(config.Certificates) != 1 || len(config.Certificates[0].Certificate) != 1 {
		return nil, ErrAuthority
	}
	cert, err := x509.ParseCertificate(config.Certificates[0].Certificate[0])
	if err != nil {
		return nil, ErrAuthority
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.usableLocked() || a.server != nil || a.clientEngine != nil {
		return nil, ErrAuthority
	}
	// A restored network can serve direct peers before fresh relay discovery.
	// No regional node is usable until signed candidates and grants arrive.
	var nodes []RegionalNode
	if a.regional != nil {
		nodes, _, err = eligible(a.regional, "relay", "derp_quic", nil, serverclock.Now())
		if err != nil {
			return nil, err
		}
	} else if only != "" {
		return nil, ErrRegionalAuthority
	}
	a.relay.mu.Lock()
	defer a.relay.mu.Unlock()
	selected := make(map[tailcfg.DERPRegionID]RegionalNode)
	controlSet := map[key.NodePublic]bool{}
	var regions []*tailcfg.DERPRegion
	var services []*tailcfg.Node
	for _, node := range nodes {
		if only != "" && only != node.NodeID {
			continue
		}
		if node.EndpointQUICPort == 0 {
			continue
		}
		g, ok := a.relay.grants[node.NodeID]
		if !ok || g.ExpiresAt <= serverclock.Now().Unix() {
			continue
		}
		// A grant the relay would refuse makes only that relay unusable: the engine still starts with the
		// others, or direct-only, instead of failing the whole runtime (a refused grant once stopped pairing).
		if e := a.verifyRelayGrantsLocked(node, cert); e != nil {
			if only != "" {
				return nil, e
			}
			diagnosticlog.TryWarn("a relay grant would be refused; that relay is not used until the next grant", "node", node.NodeID, "error", e)
			continue
		}
		if a.current != nil {
			for _, peer := range meshControlPeers(g, *a.current) {
				controlSet[peer] = true
			}
		}
		id := regionalID(node.NodeID)
		if _, exists := selected[id]; exists {
			return nil, errors.New("regional node identifier collision")
		}
		service, e := a.relayServiceLocked(node, g)
		if e != nil {
			return nil, e
		}
		if service != nil {
			services = append(services, service)
		}
		selected[id] = node
		regions = append(regions, regionForNode(node))
	}
	if len(regions) == 0 && only != "" {
		return nil, ErrRegionalAuthority
	}
	a.setRelayNodesLocked(selected)
	a.relay.updateUsagePeersLocked(a.current.Peers)
	a.relay.node = RegionalNode{}
	if len(regions) != 0 {
		a.relay.node = selected[regions[0].RegionID]
	}
	a.relay.peerNodes = services
	a.relay.controlPeers = a.relay.controlPeers[:0]
	for peer := range controlSet {
		a.relay.controlPeers = append(a.relay.controlPeers, peer)
	}
	sort.Slice(a.relay.controlPeers, func(i, j int) bool { return a.relay.controlPeers[i].Compare(a.relay.controlPeers[j]) < 0 })
	a.relay.config = config.Clone()
	if only == "" {
		a.relay.regionalRecoveryConfigured = true
		a.relay.recovery = a.newRegionalRecoveryLocked()
	}
	a.relay.factory = a.regionalCarrierFactory(config, [32]byte{}, key.DiscoPublic{})
	return regions, nil
}

// relayServiceLocked adapts a signed discovery service without granting it
// application access. a.mu is held by callers.
func (a *Authority) relayServiceLocked(node RegionalNode, g peernetwork.RelayGrant) (*tailcfg.Node, error) {
	if g.PeerRelay == nil {
		return nil, nil
	}
	ownDisco := mesh.DiscoPublicForNode(a.private).DiscoPublic
	if g.DiscoPublicKey != derpquic.DiscoKeyString(ownDisco) || !g.PeerRelay.Valid() {
		return nil, ErrAuthority
	}
	relayKey, e := derpquic.ParseKey(g.PeerRelay.WireGuardPublicKey)
	if e != nil {
		return nil, e
	}
	discoKey, e := derpquic.ParseDiscoKey(g.PeerRelay.DiscoPublicKey)
	if e != nil {
		return nil, e
	}
	if g.PeerRelay.VirtualAddress == a.current.Self.VirtualAddress || g.PeerRelay.WireGuardPublicKey == a.current.Self.WireGuardPublicKey {
		return nil, ErrAuthority
	}
	for _, p := range a.current.Peers {
		sameAddress := p.Identity.VirtualAddress == g.PeerRelay.VirtualAddress
		sameKey := p.Identity.WireGuardPublicKey == g.PeerRelay.WireGuardPublicKey
		if sameAddress || sameKey {
			if !sameAddress || !sameKey || p.Identity.DiscoPublicKey != g.PeerRelay.DiscoPublicKey {
				return nil, ErrAuthority
			}
		}
	}
	return &tailcfg.Node{ID: 1 << 60, StableID: tailcfg.StableNodeID(node.NodeID), Name: node.NodeID, Key: relayKey, DiscoKey: discoKey, Addresses: []netip.Prefix{netip.PrefixFrom(netip.MustParseAddr(g.PeerRelay.VirtualAddress), 128)}, HomeDERP: regionalID(node.NodeID), Cap: tailcfg.CurrentCapabilityVersion, Hostinfo: (&tailcfg.Hostinfo{}).View()}, nil
}

// DiscoveryPublicKey returns Tailcat's deterministic discovery identity for the
// staged registration key, or the current committed key. Private bytes stay local.
func (a *Authority) DiscoveryPublicKey() (string, error) { return a.discoveryPublicKey("") }
func (a *Authority) discoveryPublicKey(expected string) (string, error) {
	var result string
	err := a.state(func(s *config.PeerNetworkState) error {
		raw := s.PrivateKey
		if len(s.PendingKey) != 0 {
			raw = s.PendingKey
		}
		private, err := privateKey(raw)
		if err != nil {
			return err
		}
		if expected != "" && derpquic.KeyString(private.Public()) != expected {
			return ErrStaleAuthority
		}
		result = derpquic.DiscoKeyString(mesh.DiscoPublicForNode(private).DiscoPublic)
		return nil
	})
	return result, err
}

// grantMembershipSet is every membership the signed configuration lets a relay grant of this expiry carry, built by
// the one function the server signs with (peernetwork.RelayGrantMemberships). Peers without a key cannot be relayed
// and are left out, as on the server.
func grantMembershipSet(cfg NetworkConfiguration, grantExpiry int64) map[derpquic.Scope]bool {
	peers := make([][]derpquic.Scope, 0, len(cfg.Peers))
	for _, p := range cfg.Peers {
		if p.Identity.WireGuardPublicKey != "" {
			peers = append(peers, p.Scopes)
		}
	}
	set := make(map[derpquic.Scope]bool)
	for _, m := range peernetwork.RelayGrantMemberships(cfg.Self.AccountID, peers, grantExpiry) {
		set[m] = true
	}
	return set
}

// membershipsConfigured reports whether every membership of a relay grant is exactly one the signed configuration
// gives this endpoint: the same resource, generation, capability, port, direction and expiry (a standing scope with
// the grant's own). A relay may carry fewer, because the server withholds peers its relay does not admit (billing),
// never a different one, and a grant never names one twice.
func membershipsConfigured(memberships []derpquic.Scope, allowed map[derpquic.Scope]bool) bool {
	seen := make(map[derpquic.Scope]bool, len(memberships))
	for _, m := range memberships {
		if !allowed[m] || seen[m] {
			return false
		}
		seen[m] = true
	}
	return true
}

// repeatsMembership reports whether part names a membership that earlier already holds.
func repeatsMembership(earlier, part []derpquic.Scope) bool {
	held := make(map[derpquic.Scope]bool, len(earlier))
	for _, m := range earlier {
		held[m] = true
	}
	return slices.ContainsFunc(part, func(m derpquic.Scope) bool { return held[m] })
}

// verifyRelayGrantsLocked checks every grant part of node exactly as the relay will.
func (a *Authority) verifyRelayGrantsLocked(node RegionalNode, cert *x509.Certificate) error {
	for _, token := range strings.Split(a.relay.tokens[node.NodeID], "\n") {
		parts := strings.Split(token, ".")
		if len(parts) != 3 {
			return ErrAuthority
		}
		header, _ := base64.RawURLEncoding.DecodeString(parts[0])
		var h struct {
			KeyID string `json:"kid"`
		}
		_ = json.Unmarshal(header, &h)
		pub, found, err := a.options.Keys.Lookup(context.Background(), h.KeyID)
		if (err != nil || !found) && a.relay.restored {
			// Checked against this configuration at restore; the relay verifies the signature. Refusing it here left a
			// CLI restarted from its cache without relays, and its first dial lost its handshake (P-15 staging).
			continue
		}
		if err != nil || !found {
			return ErrAuthority
		}
		verifier := derpquic.Verifier{Issuer: a.options.Issuer, NodeID: node.NodeID, NodeGeneration: node.NodeGeneration, ProcessEpoch: node.ProcessEpoch, Keys: map[string]ed25519.PublicKey{h.KeyID: pub}}
		if _, err := verifier.Verify(token, tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}, serverclock.Now()); err != nil {
			return err
		}
	}
	return nil
}

// relayCredential is the grant a carrier for node presents on each dial. A new dial that meets an expired grant
// asks for a fresh one on demand (spaced and coalesced by Run) and fails retryably; the relay region is never
// locked out.
func (a *Authority) relayCredential(node RegionalNode, renewing bool) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		token, err := a.relayToken(node, renewing)
		// On the node's own missing-grant backoff (apart from its refusals, which a delivered message resets): a relay
		// withheld from every grant was otherwise asked for on every dial and every 1 s authority poll.
		source := missingGrantSource + node.NodeID
		switch {
		case err == nil:
			a.refusals.reset(source)
		case (errors.Is(err, ErrRelayGrantExpired) || errors.Is(err, errRelayNotCurrent)) && a.refusals.due(source, time.Now()):
			a.RequestRefresh()
		}
		return token, err
	}
}

// errRelayNotCurrent is a relay missing from this machine's current relay set, or a grant not yet issued for
// its current process: a refresh that landed in a heartbeat gap, a relay marked draining or full, or a set that
// expired before its refresh. derpquic latches every credential error except ErrExpired for the carrier's
// lifetime and magicsock's reader stops on it, so this was a relay dead until a restart (a test Mac 2026-11-05,
// F3-15 N13). As expired authority it is refetched and retried under magicsock's relay reconnect backoff, as
// Tailscale's DERP client redials after every failure (wgengine/magicsock/derp.go runDerpReader). A relay
// that is listed again under another identity stays refused: its region changes and gets a new carrier.
var errRelayNotCurrent = fmt.Errorf("relay is not in this machine's current relay set; waiting for fresh relay authority: %w", derpquic.ErrExpired)

// relayToken is node's current grant, refused when the relay moved or its grant does not match.
func (a *Authority) relayToken(node RegionalNode, renewing bool) (string, error) {
	a.relay.mu.Lock()
	defer a.relay.mu.Unlock()
	grant, tokens := a.relay.grants[node.NodeID], a.relay.tokens
	current, listed := a.relay.nodes[regionalID(node.NodeID)]
	if node.NodeID == "" || listed && (current.NodeID != node.NodeID || current.NodeGeneration != node.NodeGeneration || current.ProcessEpoch != node.ProcessEpoch || current.TLSSPKISHA256 != node.TLSSPKISHA256) {
		return "", ErrAuthority // the relay moved: its region is redefined and magicsock builds a new carrier
	}
	if !listed || grant.NodeGeneration != node.NodeGeneration || grant.ProcessEpoch != node.ProcessEpoch {
		return "", errRelayNotCurrent
	}
	now := serverclock.Now().Unix()
	if kept := a.relay.retained; kept != nil {
		old := kept.grants[node.NodeID]
		if old.NodeGeneration == node.NodeGeneration && old.ProcessEpoch == node.ProcessEpoch && old.ExpiresAt > now {
			if !renewing {
				// Authenticating with the narrowed grant would fence live carriers
				// before they can deliver session closes. Wait out the grace.
				return "", errRelayNotCurrent
			}
			grant, tokens = old, kept.tokens
		}
	}
	if grant.ExpiresAt <= now {
		return "", ErrRelayGrantExpired
	}
	return tokens[node.NodeID], nil
}

type retainedRelayGrants struct {
	tokens map[string]string
	grants map[string]peernetwork.RelayGrant
}

// relaysMoved reports whether next grants a relay process previous did not: a relay added, restarted or moved.
func relaysMoved(previous, next map[string]peernetwork.RelayGrant) bool {
	for node, g := range next {
		if old, ok := previous[node]; !ok || old.NodeGeneration != g.NodeGeneration || old.ProcessEpoch != g.ProcessEpoch {
			return true
		}
	}
	return false
}

// relayGrantDiff reports whether next drops some membership of previous and whether it adds one; a renewal of the same
// memberships is neither.
func relayGrantDiff(previous, next map[string]peernetwork.RelayGrant) (removed, added bool) {
	scopes := func(grants map[string]peernetwork.RelayGrant) map[string]bool {
		set := map[string]bool{}
		for node, g := range grants {
			for _, s := range g.Memberships {
				set[fmt.Sprint(node, "|membership|", s.ResourceKind, "|", s.ResourceID, "|", s.ResourceGeneration, "|", s.Capability, "|", s.Direction, "|", s.Port)] = true
			}
		}
		return set
	}
	before, after := scopes(previous), scopes(next)
	for k := range before {
		removed = removed || !after[k]
	}
	for k := range after {
		added = added || !before[k]
	}
	return removed, added
}

// setRelayNodesLocked installs the current relay set and remembers each region's relay; a.relay.mu held.
func (a *Authority) setRelayNodesLocked(nodes map[tailcfg.DERPRegionID]RegionalNode) {
	a.relay.nodes = nodes
	if len(a.relay.listed) > 2*MaxRegionalCandidates {
		a.relay.listed = nil // bounded: relays long gone are forgotten, the current set is kept below
	}
	if a.relay.listed == nil {
		a.relay.listed = make(map[tailcfg.DERPRegionID]RegionalNode, len(nodes))
	}
	for id, node := range nodes {
		a.relay.listed[id] = node
	}
}

func (a *Authority) regionalCarrierFactory(config *tls.Config, namespace [32]byte, disco key.DiscoPublic) magicsock.DERPCarrierFactory {
	return func(_ key.NodePrivate, region func() *tailcfg.DERPRegion) magicsock.DERPCarrier {
		r := region()
		a.relay.mu.Lock()
		var node RegionalNode
		if r != nil {
			node = a.relay.nodes[r.RegionID]
			// The relay this region was defined for, while it is momentarily unlisted; its dials then wait as
			// errRelayNotCurrent until it is listed again. Another identity under the same ID is not used.
			if listed := a.relay.listed[r.RegionID]; node.NodeID == "" && regionForNode(listed).RegionName == r.RegionName {
				node = listed
			}
		}
		a.relay.mu.Unlock()
		credential := a.relayCredential(node, false)
		renew := a.relayCredential(node, true)
		nodeTLS, pinErr := nodetls.ClientConfig(config, node.TLSSPKISHA256)
		if pinErr != nil {
			// Signed candidates are validated on ingestion; fail closed if unavailable.
			nodeTLS = config.Clone()
			nodeTLS.VerifyConnection = func(tls.ConnectionState) error { return nodetls.ErrIdentity }
		}
		if nodeTLS.ServerName == "" {
			nodeTLS.ServerName = node.EndpointHost // dialed at its verified address, still verified as its name
		}
		client := derpquic.NewClient(derpquic.ClientConfig{Address: net.JoinHostPort(node.DialHost(), strconv.Itoa(int(node.EndpointQUICPort))), TLS: nodeTLS.Clone(), Credential: credential, RenewCredential: renew, Namespace: namespace, GenerationDisco: disco})
		var carrier magicsock.DERPCarrier = client
		if node.EndpointTCPPort != 0 && contains(node.Transports, "derp_wss") {
			u := (&url.URL{Scheme: "wss", Host: net.JoinHostPort(node.EndpointHost, strconv.Itoa(int(node.EndpointTCPPort))), Path: "/derp"}).String()
			wss := derpquic.WSSClientConfig{URL: u, DialAddress: net.JoinHostPort(node.DialHost(), strconv.Itoa(int(node.EndpointTCPPort))), TLS: nodeTLS.Clone(), Proxy: relayWSSProxy, Credential: credential, RenewCredential: renew, Namespace: namespace, GenerationDisco: disco}
			wss.Tunnel = relayTunnel(node)
			carrier = derpquic.NewFallbackCarrier(client, derpquic.NewWSSClient(wss), 5*time.Second)
		}
		if a.options.TestOnlyDERPCarrier != nil {
			carrier = a.options.TestOnlyDERPCarrier(carrier)
		}
		return &usageObservedCarrier{DERPCarrier: carrier, authority: &a.relay, node: node, namespace: namespace, refresh: func() { a.relayRefused(node.NodeID) }, admitted: func() { a.relayAdmitted(node.NodeID) }}
	}
}

// relayWSSProxy gives the relay's WebSocket fallback (the path that works when UDP is blocked) the client's own proxy
// choice: administrator, environment, then the OS proxy including PAC.
var relayWSSProxy = httptransport.ProxyFunc(httptransport.DefaultProxySource())

// relayTunnel dials a relay's signed carrier tunnel (checked with the set, RegionalCandidates.Check); nil without one,
// and nil for an unpinned relay, whose inner TLS would trust the system roots an inspecting proxy satisfies.
func relayTunnel(node RegionalNode) func(context.Context) (net.Conn, error) {
	if node.TunnelURL == "" || node.TLSSPKISHA256 == "" {
		return nil
	}
	return func(ctx context.Context) (net.Conn, error) {
		return carriertunnel.Dial(ctx, carriertunnel.DialConfig{URL: node.TunnelURL, Proxy: relayWSSProxy})
	}
}
