package derpquic

import (
	"context"
	"encoding/binary"
	"log/slog"
	"slices"
	"time"

	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=keyed-peer-connection-registry
	"tailscale.com/types/key"
)

// During an update a machine's old and new pb serve the same key side by side, each with WireGuard sessions the other cannot read.
// So every packet names the process it is for: the relay gives it to that process's connection or drops it, and never guesses from
// what it saw pass by. A relay that has seen nothing yet routes as well as one that has seen everything.
//
// Prior art: teleport keeps every connection of a node apart, a stream stays on its own and a new dial takes the newest
// (lib/reversetunnel/local_cluster.go addConn, getRemoteConn); netbird's peers agree on the relay of each connection
// (shared/relay/client/manager.go RelayInstanceAddress, OpenConn). Tailscale's DERP server gives a key's packets to the connection that
// sent last (derp/derpserver/derpserver.go dupClientSet, multiForwarder): it never has two processes in use on one key.

// Process is the id of one start of an engine: the number of its process, higher in every later one of the machine, then random
// bytes. A connection says it once, before its grant. It names a connection among those admitted for a key and is no right.
type Process [8]byte

// NewestProcess, as a packet's destination, is the process with the highest number, for a sender that knows none. AllProcesses is
// every one of them, for a control packet whose sender got no answer from the newest.
var (
	NewestProcess Process
	AllProcesses  = Process{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}
)

func (p Process) number() uint32 { return binary.BigEndian.Uint32(p[:]) }

// dupSet is every connection of a route key that has more than one (Tailscale dupClientSet); nil in the common case.
type dupSet struct {
	members []*peerConn // registration order, oldest first
}

// maxRouteConnections bounds the connections one route key keeps: an update's two processes plus a reconnect each.
const maxRouteConnections = 4

// newest is the connection of the process with the highest number, the last registered one of equals.
func newest(members []*peerConn) *peerConn {
	p := members[0]
	for _, q := range members[1:] {
		if q.process.number() >= p.process.number() {
			p = q
		}
	}
	return p
}

// registerLocked adds p to its route's connections; s.peers holds the newest process's. It returns a member dropped past
// maxRouteConnections, already unregistered, for the caller to end.
func (s *Server) registerLocked(route key.NodePublic, p *peerConn) (dropped *peerConn) {
	members := s.membersLocked(route)
	if slices.Contains(members, p) {
		return nil
	}
	p.usedAt = time.Now()
	if p.process != NewestProcess || s.processLocked(route, p.process) == nil { // a process that is back is here now, whatever it left behind
		s.mesh.announce(meshPresent, route, p.process)
	}
	if len(members) == 0 {
		s.peers[route] = p
		return nil
	}
	members = append(slices.Clone(members), p)
	s.dups[route] = &dupSet{members: members}
	s.peers[route] = newest(members)
	if len(members) > maxRouteConnections {
		// An older connection of a process that made a new one goes first, then the one that sent the longest time ago: open streams
		// send every few seconds, so an old process that has some stays (an open terminal, four updates later).
		older := func(q *peerConn) bool {
			return slices.ContainsFunc(members[slices.Index(members, q)+1:], func(o *peerConn) bool { return o.process == q.process && q.process != NewestProcess })
		}
		dropped = slices.MinFunc(members[:len(members)-1], func(a, b *peerConn) int {
			if a, b := older(a), older(b); a != b {
				if a {
					return -1
				}
				return 1
			}
			return a.usedAt.Compare(b.usedAt)
		})
		s.unregisterLocked(dropped)
	}
	return dropped
}

// unregisterLocked removes p from its route: the route is gone with its last connection.
func (s *Server) unregisterLocked(p *peerConn) {
	route := routeKey(p.key, p.namespace)
	members := s.membersLocked(route)
	if !slices.Contains(members, p) {
		return
	}
	members = slices.DeleteFunc(slices.Clone(members), func(q *peerConn) bool { return q == p })
	switch len(members) {
	case 0:
		delete(s.peers, route)
	case 1:
		delete(s.dups, route) // back to a single connection
		s.peers[route] = members[0]
	default:
		s.dups[route] = &dupSet{members: members}
		s.peers[route] = newest(members)
	}
	if s.processLocked(route, p.process) == nil {
		s.mesh.announce(meshGone, route, p.process)
	}
}

// membersLocked is the connections of route, oldest first; the caller does not change it.
func (s *Server) membersLocked(route key.NodePublic) []*peerConn {
	if d := s.dups[route]; d != nil {
		return d.members
	}
	if p := s.peers[route]; p != nil {
		return []*peerConn{p}
	}
	return nil
}

// logShared tells of one more connection for a key that has members of them now, and of one ended by the cap: a line per
// second each, so a storm of reconnects does not fill the log.
func (s *Server) logShared(g Grant, members int, dropped bool) {
	attrs := []slog.Attr{slog.Int("connections", members), slog.Uint64("generation", g.Generation), slog.String("account_id", g.AccountID), slog.String("endpoint_id", g.EndpointID)}
	if members > 1 && oncePerSecond(&s.lastSharedLog) {
		slog.LogAttrs(context.Background(), slog.LevelInfo, "relay key has several connections", attrs...)
	}
	if dropped && oncePerSecond(&s.lastDroppedLog) {
		slog.LogAttrs(context.Background(), slog.LevelInfo, "relay connection dropped, too many for its key", attrs...)
	}
}

// registeredLocked reports whether p is one of its route's connections.
func (s *Server) registeredLocked(p *peerConn) bool {
	if p == nil {
		return false
	}
	route := routeKey(p.key, p.namespace)
	if s.peers[route] == p {
		return true
	}
	d := s.dups[route]
	return d != nil && slices.Contains(d.members, p)
}

// registeredConnsLocked is every registered connection, each once: a caller may unregister them while it walks.
func (s *Server) registeredConnsLocked() []*peerConn {
	conns := make([]*peerConn, 0, len(s.peers))
	for route, p := range s.peers {
		if d := s.dups[route]; d != nil {
			conns = append(conns, d.members...)
			continue
		}
		conns = append(conns, p)
	}
	return conns
}

// processLocked is route's connection of exactly this process, nil without one: of several the one that sent last, for a process
// that made a new connection has left the one before, and one that only tries a second carrier goes on with the first.
func (s *Server) processLocked(route key.NodePublic, process Process) (found *peerConn) {
	d := s.dups[route]
	if d == nil {
		if p := s.peers[route]; p != nil && p.process == process {
			return p
		}
		return nil
	}
	for _, p := range d.members {
		if p.process == process && (found == nil || !p.usedAt.Before(found.usedAt)) {
			found = p
		}
	}
	return found
}

// memberLocked is route's connection a packet for process goes to, nil when that process is not connected here. NewestProcess is
// the newest one allowed, the caller's authorization of the pair, admits (a new process's grant can still be arriving in parts), else the newest.
func (s *Server) memberLocked(route key.NodePublic, process Process, allowed func(*peerConn) bool) *peerConn {
	if process != NewestProcess {
		return s.processLocked(route, process)
	}
	if d := s.dups[route]; d != nil {
		if admitted := slices.DeleteFunc(slices.Clone(d.members), func(p *peerConn) bool { return !allowed(p) }); len(admitted) > 0 {
			return newest(admitted)
		}
	}
	return s.peers[route]
}

// hereLocked is memberLocked, but nil for a process that connected to another relay after it last sent anything here: it left this one,
// which may take its idle timeout to notice. If it only has both, the other relay has it too, until it sends here again.
func (s *Server) hereLocked(route key.NodePublic, process Process, allowed func(*peerConn) bool) *peerConn {
	q := s.memberLocked(route, process, allowed)
	if q != nil && process != NewestProcess && s.mesh.heldSince(route, process).After(q.usedAt) {
		return nil
	}
	return q
}

// goneEvery spaces how often a connection is told of the same process that is gone.
const goneEvery = 250 * time.Millisecond

// tellGoneLocked tells p that process, which it sends to, is connected nowhere while another process of the same peer is here: that one
// knows whether the other still lives. It reports false when none is that p may reach: the answer would show a stranger that the peer
// is online. The relay that has one judges the same (Mesh.deliver).
func (s *Server) tellGoneLocked(p *peerConn, peer key.NodePublic, process Process, now time.Time) bool {
	if !slices.ContainsFunc(s.membersLocked(routeKey(peer, p.namespace)), func(q *peerConn) bool { return s.controlAllowedLocked(p, q, true, now) }) {
		return false
	}
	p.sendGone(peer, process, now)
	return true
}

// sendGone tells p that this process of peer is gone, at most every goneEvery.
func (p *peerConn) sendGone(peer key.NodePublic, process Process, now time.Time) {
	if p.goneProcess == process && now.Sub(p.goneAt) < goneEvery || len(p.control) > 0 { // as sendOutdated: it never fills the queue
		return
	}
	select {
	case p.control <- controlFrame{frameGone, append(peer.AppendTo(nil), process[:]...)}:
		p.goneProcess, p.goneAt = process, now
	default:
	}
}

// decodeGone reads a frameGone.
func decodeGone(b []byte) (peer key.NodePublic, process Process, err error) {
	if len(b) != 32+len(process) {
		return peer, process, ErrProtocol
	}
	peer, process = addressed(b)
	return peer, process, nil
}
