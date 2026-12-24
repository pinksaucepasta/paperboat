package derpquic

import (
	"slices"
	"time"

	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=keyed-peer-connection-registry
	"tailscale.com/types/key"
)

// Every connection admitted for one route key stays registered (L15: during an update a machine's old and new runtime
// worker hold the same key; the old one keeps its sessions while the new one serves). This is Tailscale's DERP server
// (derp/derpserver/derpserver.go: clientSet, dupClientSet, registerClient, unregisterClient and noteClientActivity
// under dupPolicy lastWriterIsActive): s.peers holds the active connection, the one packets for the key go to. The
// newest registration is active; a member that sends becomes active; when the active one leaves, the most recent
// sender still registered (else the newest member) is promoted. Unlike Tailscale the set is capped at
// maxRouteConnections: past it the oldest member is ended.
//
// A peer that has a WireGuard session with one member keeps getting that member (sessionHolderLocked): the session's keys
// are that worker's alone. Sent to another one, its packets were lost until the holder happened to send, and a handshake
// there replaced the session, which ended every stream the older worker still served (2026-12-24: the second of two
// updates in a row stopped open terminals and pb ssh for good). Tailscale never has two processes in use on one key.

// dupSet is every connection of a route key that has more than one (Tailscale dupClientSet); nil in the common case.
type dupSet struct {
	members []*peerConn // registration order, oldest first, the active one included
	senders []*peerConn // members that sent, least to most recently, each at most once (Tailscale sendHistory)
}

// maxRouteConnections bounds the connections one route key keeps: an update's two workers plus a reconnect each.
const maxRouteConnections = 4

// registerLocked makes p the route's active connection and keeps the others (Tailscale registerClient). It returns a
// member dropped past maxRouteConnections, already unregistered, for the caller to end.
func (s *Server) registerLocked(route key.NodePublic, p *peerConn) (dropped *peerConn) {
	old := s.peers[route]
	s.peers[route] = p
	if old == nil {
		s.mesh.announce(meshPresent, route)
		return nil
	}
	if old == p {
		return nil
	}
	d := s.dups[route]
	if d == nil {
		d = &dupSet{members: []*peerConn{old}}
		if old.sent { // Tailscale seeds sendHistory with the connection that was there
			d.senders = []*peerConn{old}
		}
		s.dups[route] = d
	}
	if !slices.Contains(d.members, p) {
		d.members = append(d.members, p)
	}
	if len(d.members) > maxRouteConnections {
		// The oldest that never sent goes first, then the least recent sender; never p, the newest.
		order := slices.DeleteFunc(slices.Clone(d.members), func(q *peerConn) bool { return slices.Contains(d.senders, q) })
		for _, q := range append(order, d.senders...) {
			if q != p {
				dropped = q
				break
			}
		}
		s.unregisterLocked(dropped)
	}
	return dropped
}

// noteSendLocked records an authorized send of p and makes p, a member of a route with several connections, the
// active one (Tailscale noteClientActivity, lastWriterIsActive).
func (s *Server) noteSendLocked(p *peerConn) {
	if p == nil {
		return
	}
	p.sent = true
	route := routeKey(p.key, p.namespace)
	d := s.dups[route]
	if d == nil || !slices.Contains(d.members, p) {
		return
	}
	s.peers[route] = p
	if n := len(d.senders); n == 0 || d.senders[n-1] != p {
		d.senders = append(slices.DeleteFunc(d.senders, func(q *peerConn) bool { return q == p }), p)
	}
}

// unregisterLocked removes p from its route (Tailscale unregisterClient): the route is gone with its last connection,
// and an active p hands the route to the most recent sender left, else the newest member.
func (s *Server) unregisterLocked(p *peerConn) {
	route := routeKey(p.key, p.namespace)
	d := s.dups[route]
	if d == nil || !slices.Contains(d.members, p) {
		if s.peers[route] == p {
			delete(s.peers, route)
			s.mesh.announce(meshGone, route)
		}
		return
	}
	d.members = slices.DeleteFunc(d.members, func(q *peerConn) bool { return q == p })
	d.senders = slices.DeleteFunc(d.senders, func(q *peerConn) bool { return q == p })
	if s.peers[route] == p {
		next := d.members[len(d.members)-1]
		if len(d.senders) > 0 {
			next = d.senders[len(d.senders)-1]
		}
		s.peers[route] = next
	}
	if len(d.members) == 1 {
		delete(s.dups, route) // back to a single connection
	}
}

// registeredLocked reports whether p is one of its route's connections, active or not.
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

const (
	// sessionLife is how long a WireGuard session lasts without a new handshake (RejectAfterTime).
	sessionLife = 3 * time.Minute
	// holderSilent is how long a member may leave a handshake without sending anything at all before the peer's next one
	// goes to another: a live worker answers, a killed one stays registered until its connection times out.
	holderSilent = 3 * time.Second
)

// peerSession is a member's WireGuard session with one peer.
type peerSession struct {
	at    time.Time // the member's last handshake message to the peer
	asked time.Time // the peer's first handshake since the member was last heard; zero without one
	heard uint64    // the member's bytes received at asked
}

func wireGuardInitiation(b []byte) bool { return len(b) > 4 && b[0] == 1 && b[1]|b[2]|b[3] == 0 }
func wireGuardResponse(b []byte) bool   { return len(b) > 4 && b[0] == 2 && b[1]|b[2]|b[3] == 0 }

// noteSessionLocked records that p opened or answered a WireGuard handshake with the peer of route dst.
func (p *peerConn) noteSessionLocked(dst key.NodePublic, data []byte, now time.Time) {
	if !wireGuardInitiation(data) && !wireGuardResponse(data) {
		return
	}
	for k, session := range p.sessions {
		if now.Sub(session.at) >= sessionLife {
			delete(p.sessions, k)
		}
	}
	if p.sessions == nil {
		p.sessions = make(map[key.NodePublic]*peerSession)
	}
	p.sessions[dst] = &peerSession{at: now}
}

// sessionHolderLocked is the connection of route that a packet from the peer of route src goes to: the member the peer has
// its WireGuard session with, else the active one.
func (s *Server) sessionHolderLocked(route, src key.NodePublic, data []byte, now time.Time) *peerConn {
	active, d := s.peers[route], s.dups[route]
	if d == nil {
		return active
	}
	var holder *peerConn
	var session *peerSession
	for _, q := range d.members {
		if held := q.sessions[src]; held != nil && now.Sub(held.at) < sessionLife && (session == nil || held.at.After(session.at)) {
			holder, session = q, held
		}
	}
	if holder == nil {
		return active
	}
	if !wireGuardInitiation(data) {
		return holder
	}
	if heard := holder.ended.bytesIn.Load(); session.asked.IsZero() || heard != session.heard {
		session.asked, session.heard = now, heard
	} else if now.Sub(session.asked) >= holderSilent {
		delete(holder.sessions, src)
		if active != holder {
			return active
		}
		others := slices.DeleteFunc(slices.Clone(d.members), func(q *peerConn) bool { return q == holder })
		return others[len(others)-1]
	}
	return holder
}
