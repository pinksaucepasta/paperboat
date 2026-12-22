package tailnet

import (
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/mesh"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"time"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=peer-path-accounting
	"tailscale.com/types/key"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=peer-path-accounting
	"tailscale.com/util/mak"
)

type UsagePath = mesh.UsagePath

// PeerUsagePath is the path selected for the peer now. A relay's node is named only when recent data crossed the same
// node in both directions. What carried bytes is PeerCarriage's to say.
func (a *Authority) PeerUsagePath(endpointID string) (UsagePath, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.usableLocked() {
		return UsagePath{Mode: "unknown"}, ErrAuthority
	}
	public, err := a.peerKeyLocked(endpointID)
	if err != nil {
		return UsagePath{Mode: "unknown"}, err
	}
	path := UsagePath{Mode: "unknown"}
	if a.clientEngine != nil {
		path = a.clientEngine.PeerUsagePath(public)
	} else if a.server != nil && a.server.server != nil {
		path = a.server.server.PeerUsagePath(public)
	}
	if path.IsRegionalRelay() {
		path.NodeID = a.relay.usageNode(public, time.Now())
	}
	return path, nil
}

// peerKeyLocked is the WireGuard key of the admitted peer endpointID. Authority.mu is held.
func (a *Authority) peerKeyLocked(endpointID string) (key.NodePublic, error) {
	if a.current == nil {
		return key.NodePublic{}, ErrAuthority
	}
	return peerKey(a.current.Peers, endpointID)
}

func peerKey(peers []NetworkPeer, endpointID string) (key.NodePublic, error) {
	for _, peer := range peers {
		if peer.Identity.EndpointID == endpointID {
			public, err := publicKey(peer.Identity.WireGuardPublicKey)
			if err != nil {
				return key.NodePublic{}, ErrAuthority
			}
			return public, nil
		}
	}
	return key.NodePublic{}, ErrAdmission
}

// PeerCarriage says what carried one peer's application bytes: the relay carriers count what they carry of each peer,
// in each direction, and everything else went directly. It is the record PathKind asks whether data crosses a hosted
// relay, so usage and the Unlimited transfer gate cannot disagree.
type PeerCarriage struct {
	relay       *relayAuthority
	observation *relayUsageObservation
}

// PeerCarriage is the carriage of the peer endpointID. It outlives the peer's admission, so a stream's last bytes are
// still attributed. An unknown peer has no relay grant, so nothing of it was relayed.
func (a *Authority) PeerCarriage(endpointID string) *PeerCarriage {
	a.mu.Lock()
	defer a.mu.Unlock()
	carriage := &PeerCarriage{relay: &a.relay, observation: &relayUsageObservation{}}
	if a.current == nil {
		return carriage
	}
	public, err := peerKey(a.installedPeersLocked(), endpointID)
	if err != nil {
		return carriage
	}
	a.relay.mu.Lock()
	defer a.relay.mu.Unlock()
	if known := a.relay.usagePeers[public]; known != nil {
		carriage.observation = known
	} else {
		mak.Set(&a.relay.usagePeers, public, carriage.observation)
	}
	return carriage
}

// Relayed claims n application bytes the host received from the peer (upload) or sent to it, and returns how many of them
// each relay node carried; the rest went directly. Relayed bytes are claimed first, so they are never counted as direct,
// and a node is never credited with more than it carried.
func (c *PeerCarriage) Relayed(upload bool, n int64) map[string]int64 {
	c.relay.mu.Lock()
	defer c.relay.mu.Unlock()
	carried := c.observation.sent
	if upload {
		carried = c.observation.received
	}
	claimed := make(map[string]int64)
	for node, bytes := range carried {
		if part := min(n, bytes); part > 0 {
			claimed[node] = part
			carried[node] -= part
			n -= part
		}
	}
	return claimed
}

// LastRelay is the relay node that carried data of the peer within the last second, or false: its data goes directly.
func (c *PeerCarriage) LastRelay() (string, bool) {
	c.relay.mu.Lock()
	defer c.relay.mu.Unlock()
	last := c.observation.send
	if c.observation.receive.at.After(last.at) {
		last = c.observation.receive
	}
	return last.node.NodeID, !last.at.IsZero() && time.Since(last.at) <= relayUsageFreshness
}

func (r *relayAuthority) usageNode(peer key.NodePublic, now time.Time) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	observation := r.usagePeers[peer]
	if observation == nil {
		return ""
	}
	seen, back := observation.send, observation.receive
	if seen.node.NodeID != back.node.NodeID || seen.node.NodeGeneration != back.node.NodeGeneration || seen.node.ProcessEpoch != back.node.ProcessEpoch || back.at.IsZero() || now.Sub(back.at) > relayUsageFreshness {
		return ""
	}
	if seen.at.IsZero() || now.Sub(seen.at) > relayUsageFreshness || seen.at.After(now) {
		return ""
	}
	current := r.nodes[regionalID(seen.node.NodeID)]
	grant, found := r.grants[seen.node.NodeID]
	if current.NodeID != seen.node.NodeID || current.NodeGeneration != seen.node.NodeGeneration || current.ProcessEpoch != seen.node.ProcessEpoch || !found || grant.NodeGeneration != seen.node.NodeGeneration || grant.ProcessEpoch != seen.node.ProcessEpoch || grant.ExpiresAt <= now.Add(serverclock.Offset()).Unix() {
		return ""
	}
	return seen.node.NodeID
}
