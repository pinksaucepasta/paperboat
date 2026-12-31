package derpquic

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/shared/addrlimit"
	"github.com/pinksaucepasta/paperboat/shared/admission"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"io"
	"log/slog"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	"github.com/quic-go/quic-go"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=keyed-peer-connection-registry
	"tailscale.com/types/key"
)

type Stats struct {
	Accepted, Denied, Forwarded, Dropped uint64
	// BytesForwarded is the payload bytes of every forwarded packet.
	BytesForwarded uint64
	Connections    int
	SharedKeys     int // keys with several connections (dupset.go)
	Draining       bool
	// DeniedBy and DroppedBy split Denied and Dropped by reason (RefusalReasonNames, DropReasonNames).
	DeniedBy  [refusalReasons]uint64
	DroppedBy [packetDropReasons]uint64
}
type Server struct {
	verifier                                             Verifier // Keys unused: the trusted set is keys
	keys                                                 atomic.Pointer[map[string]ed25519.PublicKey]
	refresher                                            atomic.Pointer[func() error]
	keysRefreshedAt                                      atomic.Int64
	mu                                                   sync.Mutex
	peers                                                map[key.NodePublic]*peerConn // the newest process's connection of each route (dupset.go)
	dups                                                 map[key.NodePublic]*dupSet   // routes with more than one connection
	fences                                               map[string]*grantFence
	fenceSweptAt                                         time.Time
	handover                                             map[string]time.Time
	handoverTimer                                        *time.Timer
	accounts                                             map[string]*budget
	accountRate                                          float64            // bytes per second an account may use here
	accountSpeeds                                        map[string]float64 // accounts held to less, in bytes per second
	connections                                          map[*quic.Conn]struct{}
	wssConnections                                       map[*peerConn]struct{}
	draining                                             bool
	startDrained                                         bool // drained by DrainBeforeServe: Serve may still start
	drainTimer                                           *time.Timer
	maintenance                                          bool // SetMaintenance
	deadline                                             time.Time
	listener                                             *quic.Listener
	transport                                            *quic.Transport
	workers                                              sync.WaitGroup
	accepted, denied, forwarded, dropped, bytesForwarded atomic.Uint64
	deniedBy                                             [refusalReasons]atomic.Uint64
	droppedBy                                            [packetDropReasons]atomic.Uint64
	lastRefusalLog, lastSharedLog, lastDroppedLog        atomic.Int64
	mesh                                                 *Mesh // nil: this relay is not linked to others (SetMesh)
	// preGrant bounds one source address's connections that have not authenticated yet. It bounds an address,
	// never the node: a peer that opens connections and stays silent holds at most its share while others
	// connect. Prior art: Tailscale's derper gives each client a handshake deadline (derp/derpserver).
	preGrant *addrlimit.Limiter
}

// preGrantPerAddress is how many unauthenticated connections one address may hold at once.
const preGrantPerAddress = 16

// admitPreGrant takes one unauthenticated connection from the address's share; release gives it back (also
// when the connection authenticates or closes, and safe to call more than once).
func (s *Server) admitPreGrant(remote string) (release func(), ok bool) {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	return s.preGrant.Admit(host, false)
}

type queued struct {
	packet
	source *peerConn
	// remote is the verified grant of a sender connected to another relay (the packet arrived over the mesh); source is nil then.
	remote *remoteSource
	// dst is the destination route key of a packet queued on a mesh link (peer is its source); zero on a carrier's queue.
	dst key.NodePublic
}
type peerConn struct {
	conn   *quic.Conn
	stream interface {
		io.Reader
		io.Writer
		SetReadDeadline(time.Time) error
		SetWriteDeadline(time.Time) error
	}
	ctx             context.Context
	cancel          context.CancelFunc
	closeFn         func(uint64, string)
	tlsState        tls.ConnectionState
	key             key.NodePublic
	namespace       [32]byte
	generationDisco key.DiscoPublic
	grant           Grant
	out             *sendQueue
	control         chan controlFrame // pongs and frameOutdated
	preGrant        func()            // gives back the connection's unauthenticated share; nil when it took none
	rate            *budget
	sequence        atomic.Uint64
	// paired remembers the last peer this connection's grant was checked against, both signed grants at the
	// time and the answer, so a run of datagrams to one peer, paired or not, costs one check (guarded by Server.mu).
	paired pairMemo
	// tokens are the signed grant tokens this carrier authenticated with (of tokenGeneration), kept to answer a mesh
	// peer's NeedGrant; guarded by Server.mu.
	tokens          []string
	tokenGeneration uint64
	ended           peerEnd // for the failure line: see peer_end.go
	process         Process // which process of its key it is of; set before it is registered
	// usedAt is when it was registered or last sent an authorized packet; goneProcess and goneAt are what tellGoneLocked said last (guarded
	// by Server.mu).
	usedAt, goneAt time.Time
	goneProcess    Process
	// outdatedAt is when its grant was last compared for tellOutdatedLocked (guarded by Server.mu).
	outdatedAt time.Time
}

type controlFrame struct {
	kind byte
	data []byte
}

type pairMemo struct {
	peer         *peerConn
	mine, theirs [sha256.Size]byte
	allowed      bool
}

func quicConfig() *quic.Config {
	return &quic.Config{EnableDatagrams: true, HandshakeIdleTimeout: 5 * time.Second, MaxIdleTimeout: 45 * time.Second, KeepAlivePeriod: 15 * time.Second, MaxIncomingStreams: 1, MaxIncomingUniStreams: -1, InitialStreamReceiveWindow: MaxControl + 5, MaxStreamReceiveWindow: MaxControl + 5, InitialConnectionReceiveWindow: 2 * MaxControl, MaxConnectionReceiveWindow: 2 * MaxControl}
}
func NewServer(v Verifier) (*Server, error) {
	if v.Issuer == "" || v.NodeID == "" || v.NodeGeneration == 0 || v.ProcessEpoch == "" || len(v.Keys) == 0 {
		return nil, ErrAdmission
	}
	keys, err := copyKeys(v.Keys)
	if err != nil {
		return nil, err
	}
	v.Keys = nil
	s := &Server{verifier: v, peers: make(map[key.NodePublic]*peerConn), dups: make(map[key.NodePublic]*dupSet), fences: make(map[string]*grantFence), accounts: make(map[string]*budget), accountRate: float64(accountBytesPerSecond), connections: make(map[*quic.Conn]struct{}), wssConnections: make(map[*peerConn]struct{}), preGrant: addrlimit.NewInFlight(preGrantPerAddress)}
	s.keys.Store(&keys)
	return s, nil
}

func (p *peerConn) context() context.Context {
	if p.conn != nil {
		return p.conn.Context()
	}
	return p.ctx
}
func (p *peerConn) close(code uint64, reason string) {
	if p.closeFn != nil {
		p.closeFn(code, reason)
		return
	}
	if p.conn != nil {
		_ = p.conn.CloseWithError(quic.ApplicationErrorCode(code), reason)
		return
	}
	if p.cancel != nil {
		p.cancel()
	}
	if c, ok := p.stream.(io.Closer); ok {
		_ = c.Close()
	}
}
func (p *peerConn) state() tls.ConnectionState {
	if p.conn != nil {
		return p.conn.ConnectionState().TLS
	}
	return p.tlsState
}

// Serve owns the QUIC transport, but the caller owns the supplied UDP socket.
func (s *Server) Serve(ctx context.Context, socket net.PacketConn, config *tls.Config) error {
	if ctx == nil || socket == nil || config == nil || len(config.Certificates) == 0 {
		return ErrProtocol
	}
	tlsConfig := config.Clone()
	tlsConfig.NextProtos = []string{ALPN}
	tlsConfig.ClientAuth = tls.RequireAnyClientCert
	tlsConfig.MinVersion = tls.VersionTLS13
	if s.mesh != nil {
		// A relay of the mesh dials with the mesh ALPN: it gets the mesh TLS (client certificate pinned to the lease's
		// directory); every other client keeps the derp-v1 configuration above, which requires a grant-bound certificate.
		tlsConfig.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			if slices.Contains(hello.SupportedProtos, nodemesh.RelayMeshALPN) {
				return s.mesh.serverTLS, nil
			}
			return nil, nil
		}
	}
	tr := &quic.Transport{Conn: socket, VerifySourceAddress: func(net.Addr) bool { return true }}
	ln, err := tr.Listen(tlsConfig, quicConfig())
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.listener != nil || s.draining && !s.startDrained {
		s.mu.Unlock()
		ln.Close()
		tr.Close()
		return ErrClosed
	}
	s.listener = ln
	s.transport = tr
	s.mu.Unlock()
	stop := context.AfterFunc(ctx, func() { s.Close() })
	defer stop()
	defer s.Close()
	if s.mesh != nil {
		s.mesh.start(ctx)
	}
	for {
		c, e := ln.Accept(ctx)
		if e != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return e
		}
		if s.mesh != nil && c.ConnectionState().TLS.NegotiatedProtocol == nodemesh.RelayMeshALPN {
			// A mesh link is another relay, not a client: it is neither a connection of this node's capacity nor refused by it.
			s.mu.Lock()
			s.workers.Add(1)
			s.mu.Unlock()
			go func() { defer safego.Report(); defer s.workers.Done(); s.mesh.accept(c) }()
			continue
		}
		s.mu.Lock()
		if s.draining {
			s.mu.Unlock()
			s.deny(RefusedDraining)
			c.CloseWithError(quic.ApplicationErrorCode(ErrDraining.Code), "relay draining")
			continue
		}
		s.mu.Unlock()
		release, ok := s.admitPreGrant(c.RemoteAddr().String())
		if !ok {
			s.deny(RefusedAdmission)
			c.CloseWithError(3, "relay unavailable")
			continue
		}
		s.mu.Lock()
		if s.draining {
			s.mu.Unlock()
			release()
			s.deny(RefusedDraining)
			c.CloseWithError(quic.ApplicationErrorCode(ErrDraining.Code), "relay draining")
			continue
		}
		s.connections[c] = struct{}{}
		s.workers.Add(1)
		s.mu.Unlock()
		go func() { defer safego.Report(); defer s.workers.Done(); s.serveConn(c, release) }()
	}
}
func (s *Server) serveConn(c *quic.Conn, release func()) {
	defer func() {
		release()
		c.CloseWithError(0, "relay closed")
		s.mu.Lock()
		delete(s.connections, c)
		for _, p := range s.registeredConnsLocked() {
			if p.conn == c {
				s.unregisterLocked(p)
			}
		}
		s.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(c.Context(), 5*time.Second)
	stream, err := c.AcceptStream(ctx)
	cancel()
	if err != nil {
		return
	}
	p := &peerConn{conn: c, stream: stream, rate: newBudget(carrierBytesPerSecond), out: newSendQueue(), control: make(chan controlFrame, 8), preGrant: release}
	s.servePeer(p)
}

func (s *Server) servePeer(p *peerConn) {
	c := p.conn
	stream := p.stream
	started := time.Now()
	var ended Grant
	defer func() { s.logPeerEnd(p, ended, started) }() // runs last, outside s.mu
	defer func() {
		if p.preGrant != nil {
			p.preGrant()
		}
		p.close(0, "relay closed")
		s.mu.Lock()
		ended = p.grant
		delete(s.wssConnections, p)
		s.unregisterLocked(p)
		s.mu.Unlock()
	}()
	stream.SetReadDeadline(time.Now().Add(5 * time.Second))
	kind, b, err := p.readProcess()
	if err != nil || kind != frameAuth && kind != frameAuthGeneration && kind != frameAuthBatch {
		s.reject(p, ErrProtocol)
		return
	}
	if err = s.authenticate(p, kind, b); err != nil {
		s.reject(p, err)
		return
	}
	if p.preGrant != nil {
		p.preGrant() // authenticated: the grant's own budgets bound it from here
	}
	stream.SetReadDeadline(time.Time{})
	stream.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err = writeFrame(stream, frameReady, nil); err != nil {
		p.fail(err)
		return
	}
	stream.SetWriteDeadline(time.Time{})
	var wg sync.WaitGroup
	wg.Add(1)
	if c != nil {
		wg.Add(1)
		go func() { defer safego.Report(); defer wg.Done(); s.readDatagrams(p) }()
	}
	go func() { defer safego.Report(); defer wg.Done(); s.writePackets(p) }()
	lease, err := admission.Admit(p.context(), time.Unix(p.grant.ExpiresAt, 0), nil)
	if err != nil {
		p.failContext() // a carrier that broke right after ready fails here too: that is its end, not a refusal
		s.reject(p, ErrExpired)
		return
	}
	defer lease.Close()
	stop := lease.Bind(p)
	defer stop()
	defer func() { p.close(0, "relay closed"); wg.Wait() }()
	for {
		kind, b, err = readFrame(stream)
		if err != nil {
			if errors.Is(err, ErrProtocol) {
				s.reject(p, ErrProtocol)
			} else {
				p.fail(err)
			}
			return
		}
		p.ended.bytesIn.Add(uint64(len(b)))
		s.mu.Lock()
		accountBudget := s.accounts[p.grant.AccountID]
		s.mu.Unlock()
		now := time.Now()
		if !p.rate.allow(now, len(b)) || accountBudget == nil {
			s.reject(p, ErrOverload)
			return
		}
		switch kind {
		case frameAuth, frameAuthGeneration, frameAuthBatch:
			if err = s.authenticate(p, kind, b); errors.Is(err, ErrExpired) {
				continue
			} else if err != nil {
				s.reject(p, err)
				return
			}
		case frameControl:
			msg, e := decodeControl(b)
			if e != nil {
				s.reject(p, e)
				return
			}
			s.route(p, msg)
		case framePing:
			if len(b) != 8 {
				s.reject(p, ErrProtocol)
				return
			}
			select {
			case p.control <- controlFrame{framePong, append([]byte(nil), b...)}:
			default:
				s.reject(p, ErrOverload)
				return
			}
		case framePong:
			if len(b) != 8 {
				s.reject(p, ErrProtocol)
				return
			}
		case framePacket:
			if c != nil {
				s.reject(p, ErrProtocol)
				return
			}
			msg, e := decodeControl(b)
			if e != nil {
				s.reject(p, e)
				return
			}
			msg.control = false
			if !s.sendAuthorized(p, msg.peer, msg.process, now) { // not the account's traffic: no tokens, no demand
				s.drop(DroppedUnauthorized)
				continue
			}
			// Payload over the account's fair-use speed waits for its tokens before the next frame is read, so the sender's TCP slows to
			// the speed (nothing is dropped); control frames are bounded by the carrier's own budget only, so a saturated account can
			// still ping and re-authenticate.
			if delay, _ := accountBudget.reserve(now, len(b), time.Hour); delay > 0 {
				select {
				case <-time.After(delay):
				case <-p.context().Done():
					p.failContext()
					return
				}
			}
			s.route(p, msg)
		default:
			s.reject(p, ErrProtocol)
			return
		}
	}
}
func (s *Server) reject(p *peerConn, err error) {
	s.deny(RefusedSession)
	var e *Error
	if !errors.As(err, &e) {
		e = ErrAdmission
	}
	// A refusal is never silent: one bounded line per second names its typed code.
	if oncePerSecond(&s.lastRefusalLog) {
		attrs := []slog.Attr{slog.Uint64("code", e.Code), slog.Any("error", err), slog.Uint64("refused_total", s.denied.Load())}
		var subject *grantAdmissionError
		if errors.As(err, &subject) {
			attrs = append(attrs, slog.String("account_id", subject.accountID), slog.String("endpoint_id", subject.endpointID))
		}
		slog.LogAttrs(context.Background(), slog.LevelInfo, "relay admission refused", attrs...)
	}
	p.end(e.Code, e.Message)
}

func oncePerSecond(last *atomic.Int64) bool {
	now, previous := time.Now().UnixNano(), last.Load()
	return now-previous >= int64(time.Second) && last.CompareAndSwap(previous, now)
}

// fenceSweepEvery is how often an admission sweeps the expired grant fences.
const fenceSweepEvery = time.Second

func (s *Server) admit(p *peerConn, g Grant, now time.Time) error {
	k, _ := ParseKey(g.WireGuardPublicKey)
	var members int
	var dropped *peerConn
	defer func() { s.logShared(g, members, dropped != nil) }() // after the lock
	s.mu.Lock()
	defer s.mu.Unlock()
	// An endpoint with more peers than one grant names sends one grant per chunk of peers, all of the
	// same generation; on its admitted connection they add up.
	// The part is merged at the commit below, after every refusal, so a refused part changes nothing.
	merging := !p.key.IsZero() && p.grant.Generation == g.Generation && p.grant.signedHash != g.signedHash && sameGrantIdentity(p.grant, g)
	if s.draining && (p.key.IsZero() || !now.Before(s.deadline)) {
		return ErrDraining
	}
	if s.maintenance || s.handedOver(g.AccountID, now) {
		return ErrDraining
	}
	id := g.AccountID + "\x00" + g.EndpointID
	// A fence outlives its grant by an hour, so the sweep need not run on every admission (it walked every fence each time).
	if now.Sub(s.fenceSweptAt) >= fenceSweepEvery {
		s.fenceSweptAt = now
		var live map[liveGrantKey]struct{}
		for id, old := range s.fences {
			if old.retainUntil > now.Unix() {
				continue
			}
			if live == nil {
				live = s.liveGrantsLocked()
			}
			if !liveIn(live, old.Grant) {
				delete(s.fences, id)
			}
		}
		// An account with no connection holds no budget: the table follows the accounts in use, not a node limit.
		connected := make(map[string]struct{})
		for _, q := range s.registeredConnsLocked() {
			connected[q.grant.AccountID] = struct{}{}
		}
		for account := range s.accounts {
			if _, ok := connected[account]; !ok {
				delete(s.accounts, account)
			}
		}
	}
	// An admitted grant's fence refuses older grants and a conflicting grant of its generation; a
	// revocation's fence (no signed grant) holds min_generation and refuses only below it. A reissue of
	// the same authority (a staged carrier generation refreshing its own copy) is not a conflict.
	// The fence of a newer worker's grant does not refuse the renewal of an older worker still registered beside it: a
	// revocation ends every connection below min_generation, so one still here was not revoked, and it may not go below
	// the generation it was admitted with, nor swap that one's grant for a conflicting one.
	renewal := !p.key.IsZero()
	older := renewal && s.registeredLocked(p) &&
		(merging || g.Generation > p.grant.Generation || g.Generation == p.grant.Generation && sameGrantAuthority(p.grant, g))
	if previous, ok := s.fences[id]; ok && (g.Generation < previous.Generation && !(older && previous.AccountID != "") || !merging && previous.AccountID != "" && g.Generation == previous.Generation && g.signedHash != previous.signedHash && !sameGrantAuthority(previous.Grant, g)) {
		return fmt.Errorf("fence (generation %d, held %d): %w", g.Generation, previous.Generation, ErrAdmission)
	}
	if !p.key.IsZero() && (p.key != k || p.grant.AccountID != g.AccountID || p.grant.EndpointID != g.EndpointID) {
		return fmt.Errorf("connection identity changed: %w", ErrAdmission)
	}
	// A renewal on a connection that was ended meanwhile (revoked, handed over, past the cap) must not register it again.
	if renewal && !s.registeredLocked(p) {
		return fmt.Errorf("connection no longer registered: %w", ErrAdmission)
	}
	// The route keeps its other connections (dupset.go): only another endpoint, or an older grant, is refused.
	old := s.peers[routeKey(k, p.namespace)]
	if old != nil && old != p {
		if old.grant.AccountID != g.AccountID || old.grant.EndpointID != g.EndpointID || g.Generation < old.grant.Generation && !older {
			return fmt.Errorf("route owned by another grant: %w", ErrAdmission)
		}
	}
	if merging {
		g = mergeGrants(p.grant, g)
	}
	if p.key.IsZero() {
		s.accepted.Add(1)
	}
	p.key = k
	p.grant = g
	// A renewal keeps the connection's place (Tailscale registers once per connection).
	if !renewal {
		if dropped = s.registerLocked(routeKey(k, p.namespace), p); dropped != nil {
			dropped.end(0, "relay: too many connections for this key")
		}
		if d := s.dups[routeKey(k, p.namespace)]; d != nil {
			members = len(d.members)
		}
	}
	// A merged part only adds peers to the admitted grant: its fence stays. Comparing the whole authority costs every peer the endpoint names, on every part.
	// An older worker's renewal never lowers it.
	if previous := s.fences[id]; previous != nil && (g.Generation < previous.Generation || merging || sameGrantAuthority(previous.Grant, g)) {
		if g.Generation >= previous.Generation {
			previous.Grant = g
		}
		previous.retainUntil = max(previous.retainUntil, now.Add(MaxGrantLifetime+MaxClockSkew).Unix())
	} else {
		next := newGrantFence(g, now)
		if previous := s.fences[id]; previous != nil {
			next.retainUntil = max(next.retainUntil, previous.retainUntil)
		}
		s.fences[id] = next
	}
	if s.accounts[g.AccountID] == nil {
		s.accounts[g.AccountID] = newAccountBudget(wireRate(s.rateForLocked(g.AccountID)))
	}
	return nil
}
func (s *Server) authorizedLocked(p, q *peerConn, now time.Time) bool {
	if p == nil || q == nil || p.namespace != q.namespace || !s.registeredLocked(p) || !s.registeredLocked(q) || s.draining && !now.Before(s.deadline) {
		return false
	}
	// Any new, merged or revoked grant changes a signed hash or the connection, so the memo cannot outlive
	// the authority it was computed from.
	if p.paired.peer != q || p.paired.mine != p.grant.signedHash || p.paired.theirs != q.grant.signedHash {
		p.paired = pairMemo{peer: q, mine: p.grant.signedHash, theirs: q.grant.signedHash, allowed: allowedAdmitted(p.grant, q.grant)}
	}
	if !p.paired.allowed {
		s.tellOutdatedLocked(p, q.grant, now)
		s.tellOutdatedLocked(q, p.grant, now)
	}
	return p.paired.allowed
}

// outdatedEvery spaces how often a connection's grant is compared for tellOutdatedLocked, whoever sends to it.
const outdatedEvery = 250 * time.Millisecond

// tellOutdatedLocked tells p that its grant is older than the one of a peer it was just refused with, so it asks for a new
// one. Nothing else tells it: a team's saved policy moves the generation of every member's rights to the team's machines,
// and only the machines hear of that. A member's open terminal over a relay hung for 16 to 21 s.
func (s *Server) tellOutdatedLocked(p *peerConn, peer Grant, now time.Time) {
	if now.Sub(p.outdatedAt) < outdatedEvery || len(p.control) > 0 {
		return
	}
	p.outdatedAt = now
	if outdated(p.grant, peer) {
		p.sendOutdated()
	}
}

// sendOutdated names the outdated grant by its generation, for a client that has already renewed it. It never fills p's
// control queue: a full one would refuse its next ping. The next refused packet tells it then.
func (p *peerConn) sendOutdated() {
	if len(p.control) > 0 {
		return
	}
	select {
	case p.control <- controlFrame{frameOutdated, binary.BigEndian.AppendUint64(nil, p.grant.Generation)}:
	default:
	}
}

// sendAuthorized reports whether p may send to this process of the peer with key k now. It tells p when that process is gone.
func (s *Server) sendAuthorized(p *peerConn, k key.NodePublic, process Process, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	dst := routeKey(k, p.namespace)
	allowed := func(q *peerConn) bool { return s.authorizedLocked(p, q, now) }
	q := s.hereLocked(dst, process, allowed)
	if q == nil && s.mesh.holds(dst, process) || q != nil && process == NewestProcess && s.mesh.holdsNewer(dst, q.process) {
		return true // not connected here: the relay that holds it judges the pair (route forwards it)
	}
	if q == nil {
		return !s.tellGoneLocked(p, k, process, now) && s.mesh.holds(dst, NewestProcess) // the relay of another process of the peer tells p
	}
	return allowed(q)
}

func (s *Server) route(p *peerConn, msg packet) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now, dst := time.Now(), routeKey(msg.peer, p.namespace)
	if msg.control && msg.process == AllProcesses {
		s.routeAllLocked(p, dst, msg, now)
		return
	}
	q := s.hereLocked(dst, msg.process, func(q *peerConn) bool { return s.controlAllowedLocked(p, q, msg.control, now) })
	if q == nil && !s.mesh.holds(dst, msg.process) && s.tellGoneLocked(p, msg.peer, msg.process, now) {
		s.drop(DroppedProcessGone)
		return
	}
	if (q == nil || msg.process == NewestProcess && s.mesh.holdsNewer(dst, q.process)) && s.forwardLocked(p, dst, msg) {
		p.usedAt = now
		return
	}
	s.deliverLocked(p, q, msg, now)
}

// controlAllowedLocked is authorizedLocked, and for a control packet the network rule as well.
func (s *Server) controlAllowedLocked(p, q *peerConn, control bool, now time.Time) bool {
	return s.authorizedLocked(p, q, now) || control && p != nil && q != nil && s.registeredLocked(p) && s.registeredLocked(q) && controlAdmitted(p.grant, q.grant)
}

// deliverLocked queues msg, from p, on q's connection if p may send there.
func (s *Server) deliverLocked(p, q *peerConn, msg packet, now time.Time) {
	if !s.controlAllowedLocked(p, q, msg.control, now) {
		s.drop(DroppedUnauthorized)
		return
	}
	p.usedAt = now
	msg.peer, msg.process = p.key, p.process
	if !q.out.push(queued{packet: msg, source: p}) {
		s.drop(DroppedQueueFull)
	}
}

// routeAllLocked gives a control packet to every process of dst, here and on the relays linked with this one.
func (s *Server) routeAllLocked(p *peerConn, dst key.NodePublic, msg packet, now time.Time) {
	members := s.membersLocked(dst)
	for _, q := range members {
		if s.processLocked(dst, q.process) == q {
			s.deliverLocked(p, q, msg, now)
		}
	}
	if !s.forwardLocked(p, dst, msg) && len(members) == 0 {
		s.drop(DroppedUnauthorized)
	}
}

// readDatagrams receives a carrier's datagrams. Over the account's fair-use speed they are shaped, not dropped: each waits in the
// carrier's queue (shapingMaxDelay at most; beyond it the buffer is full and the datagram is dropped) and is forwarded, in order, when
// its tokens are there, so the account's own transport settles at its speed. One goroutine owns the reassembler: inline while the queue
// is idle, the shaper goroutine while it is not.
func (s *Server) readDatagrams(p *peerConn) {
	defer p.close(0, "relay closed")
	var r reassembler
	forward := func(b []byte, now time.Time) bool {
		msg, ok, e := r.accept(b, now, func(k key.NodePublic, process Process) bool { return s.sendAuthorized(p, k, process, now) })
		if e != nil {
			s.reject(p, e)
			return false
		}
		if ok {
			s.route(p, msg)
		}
		return true
	}
	type shaped struct {
		b  []byte
		at time.Time
	}
	queue := make(chan shaped, 4096)
	var waiting atomic.Int32 // datagrams queued or being forwarded by the shaper goroutine
	// The shaper goroutine starts with the first datagram that has to wait: an idle carrier costs no goroutine.
	startShaper := sync.OnceFunc(func() {
		go func() {
			defer safego.Report()
			timer := time.NewTimer(time.Hour)
			defer timer.Stop()
			for {
				select {
				case <-p.context().Done():
					return
				case item := <-queue:
					if wait := time.Until(item.at); wait > 0 {
						timer.Reset(wait)
						select {
						case <-timer.C:
						case <-p.context().Done():
							return
						}
					}
					ok := forward(item.b, time.Now())
					waiting.Add(-1)
					if !ok {
						return
					}
				}
			}
		}()
	})
	for {
		b, err := p.conn.ReceiveDatagram(p.context())
		if err != nil {
			return // the stream read in servePeer sees the same connection error and records it
		}
		p.ended.bytesIn.Add(uint64(len(b)))
		now := time.Now()
		s.mu.Lock()
		account := s.accounts[p.grant.AccountID]
		s.mu.Unlock()
		if !p.rate.allow(now, len(b)) || account == nil {
			s.drop(DroppedRateLimited)
			continue
		}
		// A datagram for a peer this one may not reach costs the carrier's budget only: it takes no account tokens and adds no demand.
		if len(b) >= fragmentHeader {
			if peer, process := fragmentPeer(b); !s.sendAuthorized(p, peer, process, now) {
				s.drop(DroppedUnauthorized)
				continue
			}
		}
		delay, ok := account.reserve(now, len(b), shapingMaxDelay)
		if !ok {
			s.drop(DroppedShaping)
			continue
		}
		if delay == 0 && waiting.Load() == 0 {
			if !forward(b, now) {
				return
			}
			continue
		}
		startShaper()
		waiting.Add(1)
		select {
		case queue <- shaped{b, now.Add(delay)}:
		default:
			waiting.Add(-1)
			s.drop(DroppedQueueFull)
		}
	}
}
func (s *Server) writePackets(p *peerConn) {
	defer p.close(0, "relay closed")
	for {
		select {
		case <-p.context().Done():
			return
		case f := <-p.control:
			p.stream.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := writeFrame(p.stream, f.kind, f.data); err != nil {
				p.fail(err) // recorded before the deferred close can add an error of its own
				return
			}
		case <-p.out.wake:
			msg, ok := p.out.pop()
			if !ok {
				continue
			}
			s.mu.Lock()
			now := time.Now()
			valid := msg.remote == nil && s.authorizedLocked(msg.source, p, now) || msg.remote != nil && s.authorizedRemoteLocked(msg.remote, p, msg.control, now)
			if msg.control {
				valid = valid || msg.source != nil && s.registeredLocked(msg.source) && s.registeredLocked(p) && controlAdmitted(msg.source.grant, p.grant)
			}
			s.mu.Unlock()
			if !valid {
				s.drop(DroppedInvalidLease)
				continue
			}
			var err error
			if msg.control {
				p.stream.SetWriteDeadline(time.Now().Add(5 * time.Second))
				err = writeFrame(p.stream, frameControl, encodeControl(msg.packet))
			} else if p.conn != nil {
				err = sendPacket(p.conn, &p.sequence, msg.packet)
			} else {
				p.stream.SetWriteDeadline(time.Now().Add(5 * time.Second))
				err = writeFrame(p.stream, framePacket, encodeControl(msg.packet))
			}
			if err != nil {
				p.fail(err)
				return
			}
			s.forwarded.Add(1)
			if !msg.control { // control frames are protocol, not payload
				p.ended.bytesOut.Add(uint64(len(msg.packet.data)))
				s.bytesForwarded.Add(uint64(len(msg.packet.data)))
			}
		}
	}
}

// SetAccountSpeed sets the speed one account may use on this relay, shared by all its carriers (a token bucket per account:
// Tailscale's DERP applies one per client the same way, derpserver.go rateLimit). Traffic above it is delayed (a bounded queue for datagrams,
// a wait before the next frame for streams), so the account's own transport settles at its speed. 0 lifts the cap to the relay's own overload ceiling (a customer-owned relay is
// never limited by Paperboat).
func (s *Server) SetAccountSpeed(mbit float64) error {
	if mbit < 0 || mbit > MaxAccountMbit {
		return ErrProtocol
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accountRate = speedBytes(mbit)
	s.applyAccountRatesLocked()
	return nil
}

// SetAccountSpeeds replaces the accounts held to less than the normal speed (each with its Mbit/s here: the plan's slower speed once
// the account carried the plan's included relay bytes this month, and its speed divided among the relays that carry it, so an account's
// speed is one bucket across relays); an empty set returns every account to the normal speed.
func (s *Server) SetAccountSpeeds(accounts map[string]float64) error {
	slow := make(map[string]float64, len(accounts))
	for account, mbit := range accounts {
		if account == "" || len(account) > 256 || mbit <= 0 || mbit > MaxAccountMbit {
			return ErrProtocol
		}
		slow[account] = speedBytes(mbit)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accountSpeeds = slow
	s.applyAccountRatesLocked()
	return nil
}

// TakeAccountDemand returns, for every account with a carrier on this relay, the bytes it offered since the last call and how many of
// them the speed limit held back, and starts a new window. The control plane divides the account's speed among its relays by it.
func (s *Server) TakeAccountDemand() map[string]AccountDemand {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]AccountDemand, len(s.accounts))
	for account, b := range s.accounts {
		out[account] = b.takeDemand()
	}
	return out
}

// AccountMbit is the speed in Mbit/s the account is held to on this relay now (the ceiling when it is not limited).
func (s *Server) AccountMbit(account string) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rateForLocked(account) * 8 / 1e6
}

// speedBytes is a cap in Mbit/s as bytes per second, 0 meaning the ceiling.
func speedBytes(mbit float64) float64 {
	if mbit <= 0 {
		return float64(accountBytesPerSecond)
	}
	return min(float64(accountBytesPerSecond), mbit*1e6/8)
}

func (s *Server) rateForLocked(account string) float64 {
	// A listed speed replaces the default: the control plane lists an account whose plan speed differs from it, a paid account's
	// 100 Mbit/s as well as a Free account's slower tier (clamping to the default held every paid account to Free's 10).
	if speed, ok := s.accountSpeeds[account]; ok {
		return speed
	}
	return s.accountRate
}

func (s *Server) applyAccountRatesLocked() {
	for account, b := range s.accounts {
		rate := wireRate(s.rateForLocked(account))
		b.setRate(rate, accountBurst(rate))
	}
}

// ValidRevocation is the shape Revoke accepts: both ids present and bounded, and a first valid
// generation of at least 2 (generation 1 was never revoked).
func ValidRevocation(account, endpoint string, minGeneration uint64) bool {
	return account != "" && endpoint != "" && len(account) <= 256 && len(endpoint) <= 256 && minGeneration >= 2
}

// Revoke fences an endpoint's grants below minGeneration, the first generation still valid: it
// closes their connections now, and only a grant of minGeneration or later is admitted again.
func (s *Server) Revoke(account, endpoint string, minGeneration uint64) error {
	if !ValidRevocation(account, endpoint, minGeneration) {
		return ErrAdmission
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id := account + "\x00" + endpoint
	previous := s.fences[id]
	var g Grant
	if previous != nil {
		g = previous.Grant
	}
	if minGeneration > g.Generation {
		g.Generation = minGeneration
		// A revoked grant stays valid on this relay until its exp, up to MaxGrantLifetime after issue on a
		// clock up to MaxClockSkew behind the issuer's, so the fence outlives every such grant.
		g.ExpiresAt = time.Now().Add(MaxGrantLifetime + MaxClockSkew).Unix()
		s.fences[id] = newGrantFence(Grant{RelayGrant: peernetwork.RelayGrant{Generation: g.Generation, ExpiresAt: g.ExpiresAt}}, time.Now())
	}
	// The fence may already hold minGeneration (a newer worker of the endpoint was admitted) while an older worker's
	// connection is still registered beside it (dupset.go): that one is revoked too.
	for _, p := range s.registeredConnsLocked() {
		if p.grant.AccountID == account && p.grant.EndpointID == endpoint && p.grant.Generation < minGeneration {
			s.unregisterLocked(p)
			p.end(1, "relay authority revoked")
		}
	}
	return nil
}
func (s *Server) Drain(deadline time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drainLocked(deadline)
}

// DrainAnnounced drains for a process shutdown: it stops admitting, gives announce (the draining heartbeat, so the
// control plane drops this node from the relay list) up to a second, then ends every carrier with the operator drain's
// ErrDraining. Clients then move to their backup relay at once, as for an operator drain, instead of freezing until a
// replacement process is ready. An account with only this relay still waits for that restart.
func (s *Server) DrainAnnounced(ctx context.Context, announce func(context.Context) error) {
	s.Drain(time.Now().Add(5 * time.Second))
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	announced := make(chan struct{})
	// announce may wait on a heartbeat already in flight before it reads ctx: the carriers end after a second regardless.
	go func() { defer safego.Report(); defer close(announced); _ = announce(ctx) }()
	select {
	case <-announced:
	case <-ctx.Done():
	}
	s.Drain(time.Now())
}

// drainLocked is Drain with s.mu held.
func (s *Server) drainLocked(deadline time.Time) {
	if !s.draining || deadline.Before(s.deadline) {
		s.deadline = deadline
	}
	s.draining = true
	// One timer for every connection, not a poll per connection under this lock (PLAN 3b R3). Revocation and the
	// connection cap close their connections where they happen (Revoke, admit).
	if s.drainTimer != nil {
		s.drainTimer.Stop()
	}
	s.drainTimer = time.AfterFunc(time.Until(s.deadline), s.closeDrained)
}

// closeDrained ends every admitted connection once the drain deadline has passed.
func (s *Server) closeDrained() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.draining {
		return
	}
	if wait := time.Until(s.deadline); wait > 0 {
		s.drainTimer = time.AfterFunc(wait, s.closeDrained)
		return
	}
	for _, p := range s.registeredConnsLocked() {
		s.reject(p, ErrDraining)
	}
}
func (s *Server) Snapshot() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	stats := Stats{Accepted: s.accepted.Load(), Denied: s.denied.Load(), Forwarded: s.forwarded.Load(), Dropped: s.dropped.Load(), BytesForwarded: s.bytesForwarded.Load(), Connections: len(s.connections) + len(s.wssConnections), SharedKeys: len(s.dups), Draining: s.draining}
	for i := range s.deniedBy {
		stats.DeniedBy[i] = s.deniedBy[i].Load()
	}
	for i := range s.droppedBy {
		stats.DroppedBy[i] = s.droppedBy[i].Load()
	}
	return stats
}

// Refusal reasons: why a carrier was refused (Stats.DeniedBy).
const (
	RefusedDraining = iota
	RefusedAdmission
	RefusedSession
	refusalReasons
)

// Drop reasons: why a packet was not forwarded (Stats.DroppedBy).
const (
	DroppedUnauthorized = iota
	DroppedQueueFull
	DroppedRateLimited
	DroppedShaping
	DroppedInvalidLease
	DroppedProcessGone
	packetDropReasons
)

// RefusalReasonNames and DropReasonNames are the fixed metric label values, indexed by reason.
var (
	RefusalReasonNames = [refusalReasons]string{"draining", "admission_limit", "session_rejected"}
	DropReasonNames    = [packetDropReasons]string{"unauthorized", "queue_full", "rate_limited", "shaping_exhausted", "invalid_lease", "process_gone"}
)

func (s *Server) deny(reason int) { s.denied.Add(1); s.deniedBy[reason].Add(1) }
func (s *Server) drop(reason int) { s.dropped.Add(1); s.droppedBy[reason].Add(1) }

// DrainBeforeServe starts the server already drained to deadline (the start lease carried the operator's drain): Serve
// still runs, but it admits no client from its first accept, and the drain timer ends nothing it never admitted.
func (s *Server) DrainBeforeServe(deadline time.Time) error {
	s.mu.Lock()
	if s.listener != nil || s.draining {
		s.mu.Unlock()
		return ErrClosed
	}
	s.startDrained = true
	s.drainLocked(deadline)
	s.mu.Unlock()
	return nil
}

func (s *Server) Close() error {
	s.mu.Lock()
	s.startDrained = false
	s.draining = true
	s.deadline = time.Now()
	if s.drainTimer != nil {
		s.drainTimer.Stop()
	}
	if s.handoverTimer != nil {
		s.handoverTimer.Stop()
	}
	ln, tr, mesh := s.listener, s.transport, s.mesh
	for c := range s.connections {
		c.CloseWithError(0, "relay stopped")
	}
	for p := range s.wssConnections {
		p.end(0, "relay stopped")
	}
	s.mu.Unlock()
	if mesh != nil {
		mesh.close()
	}
	if ln != nil {
		ln.Close()
	}
	if tr != nil {
		tr.Close()
	}
	return nil
}
func (s *Server) Wait() {
	s.workers.Wait()
	if s.mesh != nil {
		s.mesh.wait()
	}
}

// Close is what the carrier's lease calls: on a revocation, and also when the carrier's own context ends, often
// before the read loop has seen the error that ended it.
func (p *peerConn) Close() error {
	p.failContext()
	p.end(ErrAdmission.Code, "relay authority revoked")
	return nil
}
