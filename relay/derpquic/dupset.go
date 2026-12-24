package derpquic

import (
	"maps"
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
// maxRouteConnections: past it the oldest member without a peer's session is ended.
//
// A peer that has a WireGuard session with one member keeps getting that member (memberForLocked): the session's keys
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
		// The oldest that never sent goes first, then the least recent sender; never p, the newest, and one a peer has its
		// session with (an old worker's open terminal, four updates later) only when all others are such too.
		order := slices.DeleteFunc(slices.Clone(d.members), func(q *peerConn) bool { return slices.Contains(d.senders, q) })
		order = slices.DeleteFunc(append(order, d.senders...), func(q *peerConn) bool { return q == p })
		dropped = order[0]
		now := time.Now()
		if free := slices.IndexFunc(order, func(q *peerConn) bool { return !q.holdsSessionLocked(now) }); free >= 0 {
			dropped = order[free]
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
	// answerWait is how long a member may leave a peer's handshake unanswered before the peer's next one goes to another
	// member: a killed worker stays registered until its connection times out. WireGuard repeats a handshake every 5 s, so
	// one lost packet does not take a peer from a live worker.
	answerWait = 8 * time.Second
	// askedLife is when a handshake without an answer says nothing any more: WireGuard would have repeated it, so it was
	// answered on a direct path the relay does not see.
	askedLife = 30 * time.Second
	// maxPeerSessions bounds a connection's notes; an account has at most 10,000 machines. A peer past it gets the active member.
	maxPeerSessions = 1 << 14
)

// peerSession is what a member's WireGuard session with one peer is judged by.
type peerSession struct {
	at    time.Time // the last handshake message between them
	asked time.Time // the peer's first handshake the member has not answered here; zero without one
}

func wireGuardInitiation(m packet) bool {
	return !m.control && len(m.data) == 148 && [4]byte(m.data) == [4]byte{1}
}
func wireGuardResponse(m packet) bool {
	return !m.control && len(m.data) == 92 && [4]byte(m.data) == [4]byte{2}
}

// noteHandshakeLocked records that p opened or answered a WireGuard handshake with the peer of route dst.
func (p *peerConn) noteHandshakeLocked(dst key.NodePublic, msg packet, now time.Time) {
	if wireGuardInitiation(msg) || wireGuardResponse(msg) {
		p.noteSessionLocked(dst, peerSession{at: now}, now)
	}
}

func (p *peerConn) noteSessionLocked(peer key.NodePublic, session peerSession, now time.Time) {
	if now.Sub(p.sessionsPruned) >= sessionLife {
		p.sessionsPruned = now
		maps.DeleteFunc(p.sessions, func(_ key.NodePublic, old peerSession) bool { return now.Sub(old.at) >= sessionLife })
	}
	if p.sessions == nil {
		p.sessions = make(map[key.NodePublic]peerSession)
	}
	if _, known := p.sessions[peer]; known || len(p.sessions) < maxPeerSessions {
		p.sessions[peer] = session
	}
}

// holdsSessionLocked reports whether a peer has a live WireGuard session with p.
func (p *peerConn) holdsSessionLocked(now time.Time) bool {
	for _, session := range p.sessions {
		if now.Sub(session.at) < sessionLife {
			return true
		}
	}
	return false
}

// memberForLocked is the member of route, which has several, that a packet from the peer of route src goes to: the one the
// peer has its WireGuard session with, else the active one, among those allowed, the caller's authorization of the pair,
// admits (a new worker's grant can still be arriving in parts).
func (s *Server) memberForLocked(d *dupSet, route, src key.NodePublic, msg packet, now time.Time, allowed func(*peerConn) bool) *peerConn {
	members := append(make([]*peerConn, 0, maxRouteConnections), d.members...)
	holder := -1
	var session peerSession
	for {
		holder = -1
		for i, q := range members {
			if q == nil {
				continue
			}
			if held, ok := q.sessions[src]; ok && now.Sub(held.at) < sessionLife && (holder < 0 || held.at.After(session.at)) {
				holder, session = i, held
			}
		}
		if holder < 0 || allowed(members[holder]) {
			break
		}
		members[holder] = nil
	}
	if holder < 0 {
		q := s.peers[route]
		for i := len(members) - 1; i >= 0 && !allowed(q); i-- {
			if members[i] != nil {
				q = members[i]
			}
		}
		if wireGuardInitiation(msg) && allowed(q) {
			q.noteSessionLocked(src, peerSession{at: now, asked: now}, now)
		}
		return q
	}
	q := members[holder]
	if !wireGuardInitiation(msg) {
		return q
	}
	if waited := now.Sub(session.asked); waited < answerWait {
		return q
	} else if waited < askedLife { // the next older one, after the oldest the newest
		for k := 1; k < len(members); k++ {
			if next := members[(holder+len(members)-k)%len(members)]; next != nil && allowed(next) {
				q = next
				break
			}
		}
	}
	q.noteSessionLocked(src, peerSession{at: now, asked: now}, now)
	return q
}
