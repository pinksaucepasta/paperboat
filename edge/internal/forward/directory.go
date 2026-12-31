// Package forward links this edge node to the other edge nodes it may forward to (Paperboat's to each other, a customer's to
// those that serve the same workspace, Config.ByWorkspace) so that a visitor who reaches a
// node that does not hold the carrier is passed on, as raw bytes, to the node that does.
//
// The forwarding node never terminates TLS: it copies the visitor's ClientHello and every later byte over an
// authenticated node link (TLS 1.3 + yamux, peers pinned by the server's peer directory, see shared/nodemesh),
// and the holder terminates TLS and serves exactly as for a direct visitor. A forwarded visitor is never
// forwarded again (hop limit 1, enforced by the holder's listener, not by a counter alone).
// Prior art: tailscale DERP mesh (derp/derpserver), teleport proxy peering (lib/proxy/peer).
package forward

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
)

// maxKeysPerPeer bounds what one authenticated peer may claim to hold (a variable only so a test can lower it).
var maxKeysPerPeer = 1 << 20

var errPeerTooManyKeys = errors.New("forward peer claims more names than a node can hold")

// Holder is one node that serves a key (a hostname or a raw TCP key).
type Holder struct {
	NodeID string
	// Instance is the process of the node whose link announced the key; empty when only the server seed lists it.
	Instance string
	Draining bool
	// Rev identifies the watch announcement this holder was listed from (0 when only the server seed lists it);
	// Refused erases the announcement only while it is still this one.
	Rev uint64
	seq uint64 // when the announcing link's watch began: a newer process of the node sorts first
}

// Source is one link's watch: a node's process. During an edge swap a node has two, the old and the new process,
// each announcing only what it serves.
type Source struct{ Node, Instance string }

// Directory is the in-memory holder map: key -> the peer nodes serving it. Two sources feed it. A peer's watch
// stream (snapshot then deltas, withdrawn when the link breaks) is authoritative while it is complete; the
// server's seed fills the gap for peers whose watch is not complete and expires unless refreshed.
type Directory struct {
	mu     sync.RWMutex
	now    func() time.Time
	region string
	ttl    time.Duration
	peers  map[string]nodemesh.Peer
	watch  map[Source]*peerWatch
	byKey  map[string]map[Source]struct{}
	seed   map[string]map[string]time.Time
	marks  map[string]string // key -> the workspace whose it is (nodemesh.Holder.Workspace)
	// portKeys are the keys of byKey and seed that name a public port, so listing the ports does not read every name; one
	// that has left both is ignored, and goes at the next Sweep.
	portKeys map[string]struct{}
	rev      uint64 // last watch announcement revision handed out
}

type peerWatch struct {
	names        map[string]uint64 // key -> revision of the peer's latest announcement of it
	complete     bool
	snapshotting bool
	pending      map[string]struct{} // names of the snapshot being received; at its end the rest of names go
	added        map[string]struct{} // names the snapshot being received brought in; dropped if it is abandoned
	draining     bool                // the process announced an edge swap replaced it
	seq          uint64
}

// NewDirectory returns an empty directory with no region yet (see SetRegion); seed entries live for seedTTL.
func NewDirectory(seedTTL time.Duration, now func() time.Time) *Directory {
	if now == nil {
		now = time.Now
	}
	return &Directory{now: now, ttl: seedTTL, peers: map[string]nodemesh.Peer{}, watch: map[Source]*peerWatch{}, byKey: map[string]map[Source]struct{}{}, seed: map[string]map[string]time.Time{}, portKeys: map[string]struct{}{}}
}

// SetRegion sets the node's own region, as the server's peer answer names it. Until it is set, no holder is
// preferred by region.
func (d *Directory) SetRegion(region string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.region = region
}

// SetPeers replaces the peer directory. What a peer that left it held is forgotten.
func (d *Directory) SetPeers(peers []nodemesh.Peer) {
	d.mu.Lock()
	defer d.mu.Unlock()
	next := make(map[string]nodemesh.Peer, len(peers))
	for _, p := range peers {
		next[p.NodeID] = p
	}
	for id := range d.peers {
		if _, ok := next[id]; !ok {
			d.dropLocked(id)
		}
	}
	d.peers = next
}

// ApplyWatch applies one frame of a link's holdings. A snapshot's names are listed as their frames arrive, and what the
// process held that the snapshot lacks goes at its last chunk, so a list sent in several frames never leaves a held
// name missing in between; add and remove are deltas.
func (d *Directory) ApplyWatch(peer Source, w nodemesh.Watch) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.peers[peer.Node]; !ok {
		return nodemesh.ErrPeerUnknown
	}
	state := d.watch[peer]
	if state == nil {
		d.rev++
		state = &peerWatch{names: map[string]uint64{}, seq: d.rev}
		d.watch[peer] = state
	}
	switch w.Kind {
	case nodemesh.WatchSnapshot:
		if !state.snapshotting {
			state.snapshotting, state.pending, state.added = true, map[string]struct{}{}, map[string]struct{}{}
		}
		for _, name := range w.Names {
			if _, dup := state.pending[name]; !dup && len(state.pending) >= maxKeysPerPeer {
				return errPeerTooManyKeys
			}
			state.pending[name] = struct{}{}
			if _, had := state.names[name]; !had {
				state.added[name] = struct{}{}
			}
			d.addNameLocked(peer, state, name) // bounded by pending: the old list is at most one more such set
		}
		if !w.More {
			return d.finishSnapshotLocked(peer, state)
		}
	case nodemesh.WatchEnd: // with no frame before it, an empty snapshot: nothing is held now
		return d.finishSnapshotLocked(peer, state)
	case nodemesh.WatchDraining:
		state.draining = true
	case nodemesh.WatchAdd:
		if state.snapshotting {
			for _, name := range w.Names {
				state.pending[name] = struct{}{}
			}
		}
		return d.addLocked(peer, state, w.Names)
	case nodemesh.WatchRemove:
		for _, name := range w.Names {
			delete(state.pending, name)
			delete(state.added, name)
			d.removeLocked(peer, state, name)
		}
	}
	return nil
}

// finishSnapshotLocked drops what the process held that the received snapshot lacks; the list is complete.
func (d *Directory) finishSnapshotLocked(peer Source, state *peerWatch) error {
	for name := range state.names {
		if _, keep := state.pending[name]; !keep {
			d.removeLocked(peer, state, name)
		}
	}
	state.snapshotting, state.pending, state.added, state.complete = false, nil, nil, true
	return nil
}

func (d *Directory) addLocked(peer Source, state *peerWatch, names []string) error {
	for _, name := range names {
		if _, dup := state.names[name]; !dup && len(state.names) >= maxKeysPerPeer {
			return errPeerTooManyKeys
		}
		d.addNameLocked(peer, state, name)
	}
	return nil
}

func (d *Directory) addNameLocked(peer Source, state *peerWatch, name string) {
	d.rev++
	state.names[name] = d.rev // a repeated announcement is a newer one: it outlives a refusal of the old
	holders := d.byKey[name]
	if holders == nil {
		holders = map[Source]struct{}{}
		d.byKey[name] = holders
		d.notePortLocked(name)
	}
	holders[peer] = struct{}{}
}

func (d *Directory) notePortLocked(key string) {
	_, tcp := nodemesh.ParseTCPKey(key)
	_, udp := nodemesh.ParseUDPKey(key)
	if tcp || udp {
		d.portKeys[key] = struct{}{}
	}
}

func (d *Directory) removeLocked(peer Source, state *peerWatch, name string) {
	delete(state.names, name)
	if holders := d.byKey[name]; holders != nil {
		delete(holders, peer)
		if len(holders) == 0 {
			delete(d.byKey, name)
		}
	}
}

func (d *Directory) clearNamesLocked(peer Source, state *peerWatch) {
	for name := range state.names {
		d.removeLocked(peer, state, name)
	}
}

func (d *Directory) dropLocked(node string) {
	for src := range d.watch {
		if src.Node == node {
			d.dropLinkLocked(src)
		}
	}
}

func (d *Directory) dropLinkLocked(src Source) {
	if state := d.watch[src]; state != nil {
		d.clearNamesLocked(src, state)
		delete(d.watch, src)
	}
}

// DropPartial forgets a half-received snapshot of src: a replacing link of the same process starts its own snapshot,
// which must not extend that partial list. A complete list stays without the names the partial brought in, so the
// process's names never vanish between the two links and abandoned partials never pile up; a process with no complete
// list yet is forgotten.
func (d *Directory) DropPartial(src Source) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if state := d.watch[src]; state != nil && state.snapshotting {
		if !state.complete {
			d.dropLinkLocked(src)
			return
		}
		for name := range state.added {
			d.removeLocked(src, state, name)
		}
		state.snapshotting, state.pending, state.added = false, nil, nil
	}
}

// DropLink withdraws everything one link's watch said: the link broke. The node's other process, if it has one
// linked, keeps what it announced; the server seed covers the gap.
func (d *Directory) DropLink(src Source) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.dropLinkLocked(src)
}

// Complete reports whether a watch snapshot from node has arrived whole.
func (d *Directory) Complete(node string) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	for src, state := range d.watch {
		if src.Node == node && state.complete {
			return true
		}
	}
	return false
}

// seedHidden reports whether node's watches outrank the seed for it: every one of its linked processes sent its whole
// snapshot. A new process's complete but still empty list does not hide the seed while the old one's is incomplete.
func (d *Directory) seedHiddenLocked(node string) bool {
	hidden := false
	for src, state := range d.watch {
		if src.Node == node {
			if !state.complete || state.snapshotting { // a half-received list may lack a name the seed has
				return false
			}
			hidden = true
		}
	}
	return hidden
}

// ApplySeed records a page of the server's holder snapshot; each entry expires after the seed TTL.
func (d *Directory) ApplySeed(page []nodemesh.Holder) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.applySeedLocked(page)
}

func (d *Directory) applySeedLocked(page []nodemesh.Holder) {
	expires := d.now().Add(d.ttl)
	for _, h := range page {
		nodes := d.seed[h.Name]
		if nodes == nil {
			nodes = make(map[string]time.Time, len(h.NodeIDs))
			d.seed[h.Name] = nodes
			d.notePortLocked(h.Name)
		}
		for _, id := range h.NodeIDs {
			nodes[id] = expires
		}
	}
}

// ReplaceSeed sets the seed to the server's whole holder snapshot: a key it no longer names has no holder and no workspace.
func (d *Directory) ReplaceSeed(all []nodemesh.Holder) {
	marks := make(map[string]string, len(all))
	for _, h := range all {
		marks[h.Name] = h.Workspace
	}
	d.mu.Lock()
	d.seed, d.marks = map[string]map[string]time.Time{}, marks
	d.applySeedLocked(all)
	d.mu.Unlock()
}

// Workspace is the mark of the workspace whose key is key, by the exact key or, unless exact, the one-label wildcard covering it; ""
// when unknown.
func (d *Directory) Workspace(key string, exact bool) string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if mark, ok := d.marks[key]; ok || exact {
		return mark
	}
	if wild, ok := nodemesh.WildcardMatch(key); ok {
		return d.marks[wild]
	}
	return ""
}

// Refused forgets that the process h names holds key: it answered that it does not. h.Rev is the revision observed
// when the forwarder chose it: a watch announcement newer than that (the carrier left and came back while the Open was
// in flight) is kept, because the refusal does not speak for it. A refusal from a process speaks only for that
// process: the node's other process and its seed entry stay. A refusal to a seed-only holder drops the seed entry (a
// seed refresh re-adds it). A concrete name matched through a wildcard key is not listed under its own key, so a
// refusal of it changes nothing: one name's refusal must not hide the wildcard from the other names.
func (d *Directory) Refused(key string, h Holder) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if h.seq != 0 { // a process announced it
		src := Source{Node: h.NodeID, Instance: h.Instance}
		if state := d.watch[src]; state != nil {
			if current, ok := state.names[key]; ok && current == h.Rev {
				d.removeLocked(src, state, key)
			}
		}
		return
	}
	if nodes := d.seed[key]; nodes != nil {
		delete(nodes, h.NodeID)
		if len(nodes) == 0 {
			delete(d.seed, key)
		}
	}
}

// Sweep deletes expired seed entries so the seed map stays bounded by what the server last said.
func (d *Directory) Sweep() {
	now := d.now()
	d.mu.Lock()
	defer d.mu.Unlock()
	for key, nodes := range d.seed {
		for id, expires := range nodes {
			if !now.Before(expires) {
				delete(nodes, id)
			}
		}
		if len(nodes) == 0 {
			delete(d.seed, key)
		}
	}
	for key := range d.portKeys {
		if d.byKey[key] == nil && d.seed[key] == nil {
			delete(d.portKeys, key)
		}
	}
}

// Holders lists the peers serving key: watch-sourced ones, plus seeded ones whose watch is not complete. When no
// peer holds the exact hostname, the holders of the one-label wildcard key covering it are listed instead (exact
// wins; raw TCP keys never match a wildcard). Order: not draining first, then the node's own region, then node id,
// then a node's newest process first and its seed entry last.
func (d *Directory) Holders(key string) []Holder {
	now := d.now()
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := d.holdersLocked(key, now)
	if _, tcp := nodemesh.ParseTCPKey(key); len(out) == 0 && !tcp {
		if wild, ok := nodemesh.WildcardMatch(key); ok {
			out = d.holdersLocked(wild, now)
		}
	}
	slices.SortFunc(out, func(a, b Holder) int {
		if a.Draining != b.Draining {
			if a.Draining {
				return 1
			}
			return -1
		}
		ar, br := d.sameRegionLocked(a.NodeID), d.sameRegionLocked(b.NodeID)
		if ar != br {
			if ar {
				return -1
			}
			return 1
		}
		if c := strings.Compare(a.NodeID, b.NodeID); c != 0 {
			return c
		}
		return cmp.Compare(b.seq, a.seq)
	})
	return out
}

func (d *Directory) holdersLocked(key string, now time.Time) []Holder {
	var out []Holder
	watched := map[string]bool{}
	for src := range d.byKey[key] {
		if peer, ok := d.peers[src.Node]; ok {
			state := d.watch[src]
			out = append(out, Holder{NodeID: src.Node, Instance: src.Instance, Draining: peer.Draining || state.draining, Rev: state.names[key], seq: state.seq})
			watched[src.Node] = true
		}
	}
	for id, expires := range d.seed[key] {
		if peer, ok := d.peers[id]; ok && !watched[id] && now.Before(expires) && !d.seedHiddenLocked(id) {
			out = append(out, Holder{NodeID: id, Draining: peer.Draining})
		}
	}
	return out
}

// sameRegionLocked reports whether peer id is in this node's region; no region known means no peer is.
func (d *Directory) sameRegionLocked(id string) bool {
	return d.region != "" && d.peers[id].Region == d.region
}

// Names counts the keys with at least one holder in the directory.
func (d *Directory) Names() int {
	now := d.now()
	d.mu.RLock()
	defer d.mu.RUnlock()
	n := len(d.byKey)
	for key, nodes := range d.seed {
		if _, watched := d.byKey[key]; watched {
			continue
		}
		for _, expires := range nodes {
			if now.Before(expires) {
				n++
				break
			}
		}
	}
	return n
}

// TCPPorts lists the public ports of the raw TCP tunnels some peer holds (nodemesh.TCPKey), ascending. The listener
// asks every reconcile tick (2 s).
func (d *Directory) TCPPorts() []nodemesh.EntryPort { return d.ports(nodemesh.ParseTCPKey) }

// ports lists the ports of the keys parse takes, as TCPPorts does.
func (d *Directory) ports(parse func(string) (nodemesh.EntryPort, bool)) []nodemesh.EntryPort {
	now := d.now()
	d.mu.RLock()
	defer d.mu.RUnlock()
	seen := map[nodemesh.EntryPort]struct{}{}
	for key := range d.portKeys {
		port, ok := parse(key)
		if !ok {
			continue
		}
		if d.byKey[key] != nil {
			seen[port] = struct{}{}
			continue
		}
		for id, expires := range d.seed[key] {
			if now.Before(expires) && !d.seedHiddenLocked(id) {
				if _, known := d.peers[id]; known {
					seen[port] = struct{}{}
					break
				}
			}
		}
	}
	ports := make([]nodemesh.EntryPort, 0, len(seen))
	for port := range seen {
		ports = append(ports, port)
	}
	slices.SortFunc(ports, func(a, b nodemesh.EntryPort) int {
		return cmp.Or(cmp.Compare(a.Port, b.Port), strings.Compare(a.Entry, b.Entry))
	})
	return ports
}
