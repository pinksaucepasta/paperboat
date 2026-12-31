package derpquic

import (
	"context"
	"encoding/binary"
	"log/slog"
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
// A peer belongs to one member, its holder, until that member's connection ends or it no longer answers: the peer's
// WireGuard session is that worker's alone. Sent to another one, its packets were lost until the holder happened to send,
// and a handshake there replaced the session, which ended every stream the older worker still served (2026-12-24: the
// second of two updates in a row stopped open terminals and pb ssh for good). An old worker leaves once it has no open
// stream, and its peers go to the newest then. Tailscale never has two processes in use on one key.
//
// The relay learns the holder from what a member sends the peer: a WireGuard handshake or data, or the answer to the peer's
// question which process it is talking to (the CLI's mesh/disco.go), which passes here on direct routes too. For a held
// peer no other member may answer that question or send discovery messages: the peer would take the other worker's address.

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
		if free := slices.IndexFunc(order, func(q *peerConn) bool { return len(q.sessions) == 0 }); free >= 0 {
			dropped = order[free]
		}
		s.unregisterLocked(dropped)
	}
	return dropped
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
	s.rememberLocked(route, p)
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

// lostHolder is a connection that broke while its worker had peers' sessions: that worker connects again. Not kept is one
// that its worker closed, since it leaves, or that fell silent: a living worker had made a new connection before the relay
// noticed. Their peers go to the newest at once.
type lostHolder struct {
	start    [8]byte
	at       time.Time
	sessions map[key.NodePublic]peerSession
}

func (s *Server) rememberLocked(route key.NodePublic, p *peerConn) {
	if failure := p.ended.failure.Load(); failure == nil || failure.Reason == "idle_timeout" || p.start == [8]byte{} || len(p.sessions) == 0 {
		return
	}
	if s.lost == nil {
		s.lost = make(map[key.NodePublic][]lostHolder)
	}
	now := time.Now()
	recent := slices.DeleteFunc(s.lost[route], func(l lostHolder) bool { return now.Sub(l.at) >= askedLife })
	s.lost[route] = append(recent[max(0, len(recent)+1-maxRouteConnections):], lostHolder{p.start, now, maps.Clone(p.sessions)})
}

// awaitsLocked reports whether msg, from the peer of route src, is a WireGuard initiation or a question to wait with: the
// worker that has the peer's session lost its connection a moment ago. Given to another one, the handshake would replace the
// session, and everything open on it would hang; so would the answer of another one. WireGuard repeats its initiation every 5 s.
// A question is a new dial, which repeats it within a second: it waits questionWait, then whoever is there answers.
func (s *Server) awaitsLocked(route, src key.NodePublic, msg packet, now time.Time) bool {
	lost, p := s.lost[route], s.peers[route]
	if len(lost) == 0 || p == nil {
		return false
	}
	question := startQuestion(msg)
	if !question && !wireGuardInitiation(msg) || s.holderLocked(p, src) != nil {
		return false
	}
	wait := answerWait
	if question {
		wait = questionWait
	}
	awaited := slices.ContainsFunc(lost, func(l lostHolder) bool {
		session, had := l.sessions[src]
		if question && session.peerStart != [8]byte{} && session.peerStart != [8]byte(msg.data[len(msg.data)-8:]) {
			return false // a new process of the peer has no session with anyone
		}
		return had && now.Sub(l.at) < wait
	})
	if question && !awaited {
		for _, l := range lost {
			delete(l.sessions, src)
		}
	}
	return awaited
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
	// answerWait is how long a member may leave a peer's handshake unanswered before the peer's next one goes to another
	// member: a killed worker stays registered until its connection times out. WireGuard repeats a handshake every 5 s, so
	// one lost packet does not take a peer from a live worker.
	answerWait = 8 * time.Second
	// askedLife is when a handshake without an answer says nothing any more: WireGuard would have repeated it, so it was
	// answered on a direct path the relay does not see.
	askedLife = 30 * time.Second
	// silentWait is answerWait for the peer's question who is there, which it asks before every dial, repeated within 0.7 s:
	// a machine back from a crash must not lose its first dial to the dead process's connection. It counts only when nothing
	// at all came from the member's QUIC connection since, no acknowledgment either (silent), or when the dial before got no
	// answer too; one that is merely slow gets questionWait.
	silentWait   = 250 * time.Millisecond
	questionWait = 2 * time.Second
	// questionLife is when a question belongs to the next dial.
	questionLife = 5 * time.Second
	// maxPeerSessions bounds a connection's notes; an account has at most 10,000 machines.
	maxPeerSessions = 1 << 14
)

// peerSession is a member's note that a peer is its own, and what the peer still waits for.
type peerSession struct {
	asked      time.Time // the peer's first handshake the member has not answered here; zero without one
	questioned time.Time // the same for the peer's question who is there
	heard      uint64    // the packets the member's connection had received by then
	passed     int       // how many of its repeats went to other members since
	again      bool      // the dial before, at most askedLife earlier, got no answer to it
	peerStart  [8]byte   // which process of the peer asked last; zero when unknown
	refused    time.Time // since when the member's grant does not admit the peer; zero while it does
	shown      bool      // the member sent the peer WireGuard packets, or claimed it, so the session is its own; false when it only answered or was asked
}

func wireGuardInitiation(m packet) bool {
	return !m.control && len(m.data) == 148 && [4]byte(m.data) == [4]byte{1}
}
func wireGuardResponse(m packet) bool {
	return !m.control && len(m.data) == 92 && [4]byte(m.data) == [4]byte{2}
}
func wireGuardData(m packet) bool {
	return !m.control && len(m.data) >= 32 && [4]byte(m.data) == [4]byte{4}
}

// startQuestion and startAnswer are the CLI's EncodeMeowPing and EncodeMeowed (peertransport/mesh/disco.go); a question
// ends with the asking process's start id. Both travel as control packets, which are not lost.
func startQuestion(m packet) bool {
	return m.control && len(m.data) == 85 && string(m.data[:5]) == "meow\x01"
}
func startAnswer(m packet) bool {
	return m.control && len(m.data) == 21 && string(m.data[:5]) == "meow\x02"
}

// discovery is a disco message (tailscale disco.Magic): over a relay, the addresses a worker can be reached at directly.
func discovery(m packet) bool { return len(m.data) > 6 && string(m.data[:6]) == "TS\U0001f4ac" }

// holderLocked is the member of p's route that peer belongs to, nil without one.
func (s *Server) holderLocked(p *peerConn, peer key.NodePublic) *peerConn {
	members := []*peerConn{p}
	if d := s.dups[routeKey(p.key, p.namespace)]; d != nil {
		members = d.members
	}
	for _, q := range members {
		if _, ok := q.sessions[peer]; ok {
			return q
		}
	}
	return nil
}

// takeLocked makes peer p's.
func (s *Server) takeLocked(p *peerConn, peer key.NodePublic, session peerSession) {
	if holder := s.holderLocked(p, peer); holder != nil {
		delete(holder.sessions, peer)
	}
	if p.sessions == nil {
		p.sessions = make(map[key.NodePublic]peerSession)
	}
	if len(p.sessions) >= maxPeerSessions {
		for other := range p.sessions {
			delete(p.sessions, other)
			break
		}
	}
	p.sessions[peer] = session
}

// claim is a start answer to no question (its nonce is zero): what a process says to the relay on a new connection.
func claim(m packet) bool { return startAnswer(m) && [8]byte(m.data[5:13]) == [8]byte{} }

// strangerLocked reports whether msg, from p, would lead peer away from the other worker it belongs to.
func (s *Server) strangerLocked(p *peerConn, peer key.NodePublic, msg packet) bool {
	if p == nil || !startAnswer(msg) && !discovery(msg) {
		return false
	}
	holder := s.holderLocked(p, peer)
	return holder != nil && holder != p && (holder.sessions[peer].passed == 0 || claim(msg))
}

// leftLocked reports whether a peer that is holder's has left p for it, so what p still sends the peer does not count: p is the
// older process. A start id begins with its process's number (the CLI's mesh.newStartID); without both, or for one process, the
// connections' order says it. An older process on a newer connection still has a peer whose question the holder only answered
// meanwhile (shown is false): the relay did not know whose it was then.
func (s *Server) leftLocked(p, holder *peerConn, shown bool) bool {
	members := s.dups[routeKey(p.key, p.namespace)].members
	earlier := slices.Index(members, p) < slices.Index(members, holder)
	process, holders := binary.BigEndian.Uint32(p.start[:]), binary.BigEndian.Uint32(holder.start[:])
	if process == holders || process == 0 || holders == 0 {
		return earlier
	}
	return process < holders && (earlier || shown)
}

// noteSentLocked records from an authorized send of p that peer is p's.
func (s *Server) noteSentLocked(p *peerConn, peer key.NodePublic, msg packet) {
	holder := s.holderLocked(p, peer)
	var session peerSession
	left := false // the peer has left p for a newer worker; p goes on trying to reach it
	var held peerSession
	if holder != nil {
		held = holder.sessions[peer]
		session.peerStart, session.shown = held.peerStart, held.shown && holder == p
		left = holder != p && s.leftLocked(p, holder, held.shown)
	}
	switch {
	case startQuestion(msg), startAnswer(msg):
		session.shown = session.shown || claim(msg) // it says so on a new connection, for a session on a direct route too
	case wireGuardInitiation(msg), wireGuardResponse(msg):
		if left {
			return
		}
		session.shown = true
	case wireGuardData(msg):
		// From a newer worker: a session older than this relay's notes, or the same worker on a new connection.
		if left {
			return
		}
		if holder == p { // what the peer waits for stays noted
			if !held.shown {
				held.shown = true
				p.sessions[peer] = held
			}
			return
		}
		session.shown = true
	default:
		return
	}
	s.takeLocked(p, peer, session)
}

// received grows with everything that comes from p's connection: QUIC acknowledges by itself what it is sent. A WebSocket
// says nothing of the kind.
func (p *peerConn) received() uint64 {
	if p.conn == nil {
		return 0
	}
	return p.conn.ConnectionStats().PacketsReceived
}

// silent reports whether nothing came from p's connection since it had received heard packets, waited ago. On a long route
// that takes three round trips to say: a lost packet is sent again after more than one.
func (p *peerConn) silent(heard uint64, waited time.Duration) bool {
	if p.conn == nil {
		return false
	}
	stats := p.conn.ConnectionStats()
	return stats.PacketsReceived == heard && waited >= 3*stats.SmoothedRTT
}

// knowProcessLocked learns from msg, which p sends, which process p is a connection of: its first message
// on a connection says so (the CLI's ClaimSessions). A process that made a new connection takes its peers along: the one
// before can have broken unnoticed and stays registered for up to 45 s then.
func (s *Server) knowProcessLocked(p *peerConn, msg packet) {
	if p == nil || !startQuestion(msg) && !startAnswer(msg) {
		return
	}
	start := [8]byte(msg.data[len(msg.data)-8:])
	route := routeKey(p.key, p.namespace)
	// A connection already removed can still be read for a moment; it takes no peers.
	if start == p.start || start == [8]byte{} || !s.registeredLocked(p) {
		return
	}
	p.start = start
	if lost := s.lost[route]; len(lost) > 0 {
		s.lost[route] = slices.DeleteFunc(lost, func(l lostHolder) bool {
			if l.start != start {
				return false
			}
			for peer, session := range l.sessions {
				if s.holderLocked(p, peer) == nil {
					s.takeLocked(p, peer, peerSession{peerStart: session.peerStart, shown: session.shown})
				}
			}
			return true
		})
	}
	d := s.dups[route]
	if d == nil {
		return
	}
	for _, before := range d.members[:max(0, slices.Index(d.members, p))] {
		if before.start != start {
			continue
		}
		for peer, session := range before.sessions {
			s.takeLocked(p, peer, peerSession{peerStart: session.peerStart, shown: session.shown})
		}
	}
}

// memberForLocked is the member of route, which has several, that a packet from the peer of route src goes to: its holder,
// else the newest one for what opens a session and the active one for the rest, among those allowed, the caller's
// authorization of the pair, admits (a new worker's grant can still be arriving in parts). A holder that does not admit
// the peer keeps it a little longer: both sides' grants change with every access rule, not at the same moment, and what
// is lost meanwhile is sent again. Given to another worker, the peer's session with this one would be gone for good.
func (s *Server) memberForLocked(d *dupSet, route, src key.NodePublic, msg packet, now time.Time, allowed func(*peerConn) bool) *peerConn {
	question := startQuestion(msg)
	var peerStart [8]byte
	if question {
		peerStart = [8]byte(msg.data[len(msg.data)-8:])
	}
	holder := slices.IndexFunc(d.members, func(q *peerConn) bool {
		session, ok := q.sessions[src]
		// A new process of the peer has no session with anyone.
		return ok && (!question || session.peerStart == peerStart || session.peerStart == [8]byte{})
	})
	if holder >= 0 {
		q := d.members[holder]
		if session := q.sessions[src]; !allowed(q) {
			wait := answerWait
			if question {
				wait = questionWait
			}
			if since := now.Sub(session.refused); since >= askedLife { // or not refused before
				session.refused = now
				q.sessions[src] = session
			}
			if (question || wireGuardInitiation(msg) || discovery(msg)) && now.Sub(session.refused) < wait {
				return q // the caller refuses it
			}
			holder = -1
		} else if !session.refused.IsZero() {
			session.refused = time.Time{}
			q.sessions[src] = session
		}
	}
	if holder < 0 {
		// An invitation to connect directly too: a worker that gets it pings the peer, which may then choose that one.
		opens := question || wireGuardInitiation(msg) || discovery(msg)
		q := s.peers[route]
		for i := len(d.members) - 1; i >= 0 && (opens || !allowed(q)); i-- {
			q = d.members[i]
			opens = opens && !allowed(q)
		}
		switch {
		case !allowed(q):
		case question:
			s.takeLocked(q, src, peerSession{questioned: now, heard: q.received(), peerStart: peerStart})
		case wireGuardInitiation(msg):
			s.takeLocked(q, src, peerSession{asked: now})
		}
		return q
	}
	q := d.members[holder]
	session := q.sessions[src]
	switch waited := now.Sub(session.asked); {
	case question:
		session.peerStart = peerStart
		waited = now.Sub(session.questioned)
		if waited >= questionLife {
			session.questioned, session.heard, session.passed, session.again = now, q.received(), 0, waited < askedLife
		} else if waited >= questionWait || waited >= silentWait && (session.again || q.silent(session.heard, waited)) {
			// To the others in turn, the newest first; the one that answers takes the peer (noteSentLocked).
			session.passed++
			others := slices.DeleteFunc(slices.Clone(d.members), func(o *peerConn) bool { return o == q || !allowed(o) })
			if n := len(others); n > 0 {
				q.sessions[src] = session
				return others[n-1-(session.passed-1)%n]
			}
		}
		q.sessions[src] = session
	case !wireGuardInitiation(msg) || waited < answerWait:
	case waited < askedLife: // the next older one, after the oldest the newest
		for k := 1; k < len(d.members); k++ {
			if next := d.members[(holder+len(d.members)-k)%len(d.members)]; allowed(next) {
				q = next
				break
			}
		}
		s.takeLocked(q, src, peerSession{asked: now, peerStart: session.peerStart})
	default:
		session.asked = now
		q.sessions[src] = session
	}
	return q
}
