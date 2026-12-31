// Copyright (c) Tailscale Inc & contributors
// SPDX-License-Identifier: BSD-3-Clause

package mesh

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/tailscale/wireguard-go/device"
	"go4.org/netipx"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/health"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/ipn"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/ipn/store/mem"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/net/netmon"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/net/netns"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/net/tsdial"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/tailcfg"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/tsd"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/types/ipproto"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/types/key"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/types/logger"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/types/nettype"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/types/views"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/util/eventbus"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/util/mak"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/wgengine"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/wgengine/filter"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/wgengine/magicsock"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/wgengine/netstack"
)

// Server owns one userspace WireGuard engine for an explicitly authorized endpoint.
// Set configuration before Start. Live policy changes use the replacement methods.
// An empty peer map denies all peers; a zero identity or missing allocation is invalid.
type Server struct {
	// usagePaths caches each peer's accounting path for usagePathTTL.
	usagePaths             usagePathCache
	TestOnlyPacketListener nettype.PacketListener
	RelayControlPeers      []key.NodePublic
	OnRelayControl         func(tailcfg.DERPRegionID, key.NodePublic, []byte) bool
	DERPCarrierFactory     CarrierFactory
	Key                    key.NodePrivate
	DiscoPrivate           key.DiscoPrivate
	LocalAddr              netip.Addr
	AllowedPeers           map[key.NodePublic]netip.Addr
	// PeerContacts are the allowed peers' direct contacts from the signed configuration, applied at Start
	// (SetPeerContacts replaces them later).
	PeerContacts map[key.NodePublic]PeerContact
	// OnLocalEndpoints, when set, is called (on its own goroutine) each time the engine's own candidate
	// addresses change, so they can be reported.
	OnLocalEndpoints func()
	Logf             logger.Logf
	// Region is an explicitly supplied bootstrap relay. Nil permits direct-only startup.
	Region *tailcfg.DERPRegion
	// OnUDP dispatches local datagram flows. Nil rejects all new inbound flows,
	// including late replies to retired outbound sockets; there is no host forwarding.
	OnUDP func(uint16) func(ConnPacketConn)
	// ServedUDPPorts restricts inbound ports. Empty denies all new inbound flows.
	ServedUDPPorts []filter.PortRange
	UDPIdleTimeout time.Duration
	// Process is higher in every later process of this machine that serves the same key (newStartID). Zero takes the time, for a
	// client, which never has two; the clock can be set back between two processes.
	Process uint32
	// ProcessDir, when set, is where the processes of this machine that serve the same key show each other that they live (holdProcess).
	ProcessDir     string
	releaseProcess func()
	lb             *locoBackend
	relayRegions   []*tailcfg.DERPRegion
	peerReadyMu    sync.Mutex
	peerReady      map[key.NodePublic]*meowWait
	relayConnects  relayConnects
	// startID is another one per Start (newStartID) and goes out on every meowed, so a peer learns this engine restarted although its
	// keys and port stayed (Tailscale's per-start disco key). peerStarts is each peer's last one; peerReadyMu guards it.
	startID    [meowNonceLen]byte
	peerStarts map[key.NodePublic][meowNonceLen]byte
	// spokenFor are the peers forgotten because another engine of them said goodbye, with their discovery keys: the engine in peerStarts
	// brings its peer back when it is heard (heardAgain). peerReadyMu guards it.
	spokenFor map[key.NodePublic]key.DiscoPublic
	asking    map[key.NodePublic]bool // peers being asked in the background, true to ask once more (askAgain); peerReadyMu guards it
	leaving   map[key.NodePublic]bool // peers whose goodbye waits for silence (peerLeft); peerReadyMu guards it
	flowsMu   sync.Mutex              // guards flows; taken last
	flows     map[key.NodePublic]*peerFlows
	// closing ends the background handshakes (awaitRelayOrDirect) when the Server closes; background counts them so
	// Close returns only after they stopped.
	closingOnce  sync.Once
	closing      context.Context
	stopClosing  context.CancelFunc
	background   sync.WaitGroup
	backgroundMu sync.Mutex // orders startBackground's count with Close
	// dropMeowed, when positive, drops that many incoming handshake answers (tests only: a lost relay packet).
	dropMeowed atomic.Int32
}

// meowWait is the outstanding handshake with one peer, shared by concurrent dials: ready closes on its answer.
type meowWait struct {
	ready   chan struct{}
	nonce   [meowNonceLen]byte
	claimed bool // an answer is being taken; peerReadyMu guards it
	// probe is the nonce of the latest dial's ping after the handshake was answered; only its answer may report a
	// restart, so a late answer (from the old process, or to an earlier ping) never resets a fresh session.
	probe [meowNonceLen]byte
	// probeAck closes on the answer to probe. probeWaiters counts the dials waiting on it: a dial while one is waiting
	// shares that probe, so an answer to it releases every dial; otherwise a dial asks under a new nonce.
	probeAck     chan struct{}
	probeWaiters int
}

// probeRetries are the waits between sends of an unanswered restart probe: a lost ping or answer is asked again
// within QUIC's 1 s handshake timeout, and a dial waits at most their sum (700 ms) before going ahead on the session
// it has. Tailscale's disco pings to an endpoint also retry at a short interval (magicsock endpoint.go
// discoPingInterval) instead of trusting one packet.
var probeRetries = []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond}

// closingContext is cancelled when the Server closes.
func (s *Server) closingContext() context.Context {
	s.closingOnce.Do(func() { s.closing, s.stopClosing = context.WithCancel(context.Background()) })
	return s.closing
}

// startBackground counts one more background task, which ends with background.Done; false once the Server closes.
func (s *Server) startBackground() bool {
	closing := s.closingContext()
	s.backgroundMu.Lock()
	defer s.backgroundMu.Unlock()
	if closing.Err() != nil {
		return false
	}
	s.background.Add(1)
	return true
}

// Start installs the explicit identity, allocation and peer policy before networking.
// No external relay inventory or identity is discovered implicitly.
func (s *Server) Start() error {
	if err := s.validateAuthority(); err != nil {
		return err
	}
	if s.lb != nil {
		return errors.New("mesh: Server.Start called twice")
	}
	if s.UDPIdleTimeout < 0 {
		return errors.New("mesh: Server.UDPIdleTimeout must not be negative")
	}
	logf := s.Logf
	if logf == nil {
		logf = logger.Discard
	}
	observe := &underlayDiagnostics{engineLabel: underlayLabel(s.Key.Public().String())}
	baseLogf := logf
	logf = func(format string, args ...any) { observe.record(format, args...); baseLogf(format, args...) }
	priv := s.Key
	reg := s.Region
	if reg != nil && reg.RegionID == 0 {
		return fmt.Errorf("missing RegionID in %v", logger.AsJSON(reg))
	}

	if s.Process == 0 {
		s.Process = uint32(time.Now().Unix())
	}
	s.startID = newStartID(s.Process)
	lb := newLocoBackend(priv)
	if !s.DiscoPrivate.IsZero() {
		lb.discoPrivate = s.DiscoPrivate
		lb.discoPublic = sync.OnceValue(func() key.DiscoPublic { return lb.discoPrivate.Public() })
	}
	if factory := s.DERPCarrierFactory; factory != nil {
		processes := PeerProcesses{Own: s.startID, Of: s.processOf, Accept: s.acceptFrom, Gone: s.processGone}
		lb.derpCarrierFactory = func(private key.NodePrivate, region func() *tailcfg.DERPRegion) magicsock.DERPCarrier {
			return factory(private, region, processes)
		}
	}
	lb.testOnlyPacketListener = s.TestOnlyPacketListener
	lb.addr, lb.addrPrefix = s.LocalAddr, pfxOf(s.LocalAddr)
	lb.allowedPeers = maps.Clone(s.AllowedPeers)
	lb.onLocalEndpoints = s.OnLocalEndpoints
	if err := lb.setRelayControlPeers(s.RelayControlPeers); err != nil {
		return err
	}
	lb.logf = logf
	lb.dm = &tailcfg.DERPMap{}
	regions := s.relayRegions
	if len(regions) == 0 && reg != nil {
		regions = []*tailcfg.DERPRegion{reg}
	}
	for _, region := range regions {
		mak.Set(&lb.dm.Regions, region.RegionID, region)
	}
	if reg != nil {
		lb.homeDERP = reg.RegionID
	}

	sys := &lb.sys
	bus := eventbus.New()
	sys.Set(bus)
	sys.Set(health.NewTracker(bus))

	netMon, err := netmon.New(bus, func(format string, args ...any) {
		logf(format, args...)
	})
	if err != nil {
		lb.Close() // closes the subsystems started so far
		return fmt.Errorf("netmon.New: %w", err)
	}
	sys.Set(netMon)

	dialer := &tsdial.Dialer{Logf: logf} // mutated below (before used)
	sys.Set(dialer)

	var store ipn.StateStore = new(mem.Store)
	sys.Set(store)

	lb.onDERPRecv = func(regionID tailcfg.DERPRegionID, src key.NodePublic, pkt []byte) bool {
		lb.heardOn(src, regionID) // every non-disco packet, WireGuard data and relay control too (magicsock OnDERPRecv)
		if s.OnRelayControl != nil && s.OnRelayControl(regionID, src, pkt) {
			return true
		}
		if !IsMeowPacket(pkt) {
			return false
		}
		if IsMeowedPacket(pkt) {
			if s.dropMeowed.Load() > 0 && s.dropMeowed.Add(-1) >= 0 {
				return true
			}
			if answer, ok := parseMeowed(pkt); ok {
				go s.meowed(src, regionID, answer)
			}
			return true
		}
		if question, ok := parseMeowPing(pkt); ok {
			go s.answerMeow(src, regionID, question)
			return true
		}
		return false
	}

	if err := createEngine(logf, lb); err != nil {
		lb.Close()
		return fmt.Errorf("createEngine: %w", err)
	}
	ns, err := newNetstack(logf, sys)
	if err != nil {
		lb.Close()
		return fmt.Errorf("newNetstack: %w", err)
	}
	ns.ProcessLocalIPs = true
	ns.ProcessSubnets = false
	ns.GetTCPHandlerForFlow = func(src, dst netip.AddrPort) (func(net.Conn), bool) {
		return nil, true
	}
	ns.GetUDPHandlerForFlow = func(src, dst netip.AddrPort) (handler func(nettype.ConnPacketConn), intercept bool) {
		var h func(ConnPacketConn)
		if dst.Addr() == lb.addr {
			if s.OnUDP != nil {
				h = s.OnUDP(dst.Port())
			}
		}
		if h == nil {
			return nil, true
		}
		return func(c nettype.ConnPacketConn) {
			if peer, ok := lb.peerByIP(src.Addr()); ok {
				c = s.trackFlow(peer, c)
			}
			h(newIdlePacketConn(newStallBoundedConn(c), s.udpIdleTimeout()))
		}, true
	}
	lb.ns = ns
	sys.Set(ns)

	dialer.UseNetstackForIP = func(ip netip.Addr) bool {
		_, ok := lb.peerByIP(ip)
		return ok
	}
	dialer.NetstackDialTCP = func(ctx context.Context, dst netip.AddrPort) (net.Conn, error) {
		return ns.DialContextTCP(ctx, dst)
	}
	dialer.NetstackDialUDP = func(ctx context.Context, dst netip.AddrPort) (net.Conn, error) {
		panic("unreachable from tailcat") // but required by Dialer currently
	}

	sys.Tun.Get().Start()

	s.lb = lb
	lb.setFilter(s.buildFilter())
	s.holdProcess() // before any relay or peer hears of this start
	if err := lb.Start(); err != nil {
		s.lb = nil
		s.leaveProcess()
		lb.Close()
		return err
	}
	if len(s.PeerContacts) > 0 {
		return s.SetPeerContacts(s.PeerContacts)
	}
	return nil
}

func (s *Server) udpIdleTimeout() time.Duration {
	if s.UDPIdleTimeout != 0 {
		return s.UDPIdleTimeout
	}
	return DefaultUDPIdleTimeout
}

// buildFilter admits only authorized sources to explicitly served local UDP ports.
func (s *Server) buildFilter() *filter.Filter { return s.buildFilterWithState(nil) }

func (s *Server) buildFilterWithState(state *filter.Filter) *filter.Filter {
	lb := s.lb
	sources := make([]netip.Prefix, 0, len(lb.allowedPeers))
	for _, addr := range lb.allowedPeers {
		sources = append(sources, pfxOf(addr))
	}
	var matches []filter.Match
	if s.OnUDP != nil && len(s.ServedUDPPorts) != 0 {
		dsts := make([]filter.NetPortRange, 0, len(s.ServedUDPPorts))
		for _, ports := range s.ServedUDPPorts {
			dsts = append(dsts, filter.NetPortRange{Net: lb.addrPrefix, Ports: ports})
		}
		matches = append(matches, filter.Match{IPProto: views.SliceOf([]ipproto.Proto{ipproto.UDP}), Srcs: sources, Dsts: dsts})
	}
	var localNets netipx.IPSetBuilder
	localNets.AddPrefix(lb.addrPrefix)
	local, _ := localNets.IPSet()
	return filter.New(matches, nil, local, tailcatULASet(), state, lb.logf)
}

// Addr returns the server's authority-allocated IPv6 address.
// It must only be called after [Server.Start].
func (s *Server) Addr() netip.Addr { return s.lb.addr }

// DialAuthorizedUDP opens one outbound connected UDP flow to an authority-listed
// peer through this server's single shared WireGuard engine. The meow exchange is
// symmetric: it installs the peer locally and proves the remote engine has admitted
// this node before application traffic is sent. No inbound application port is
// enabled by this operation.
func (s *Server) DialAuthorizedUDP(ctx context.Context, peer key.NodePublic, disco key.DiscoPublic, ap netip.AddrPort) (ConnPacketConn, error) {
	if ctx == nil || s.lb == nil || peer.IsZero() || disco.IsZero() || !ap.IsValid() {
		return nil, errors.New("mesh: invalid authorized UDP peer")
	}
	s.lb.mu.Lock()
	address := s.lb.allowedPeers[peer]
	s.lb.mu.Unlock()
	if ap.Addr() != address {
		return nil, errors.New("mesh: invalid authorized UDP peer")
	}
	s.leaveOldProcess(peer)
	if err := s.prepareAuthorizedPeer(ctx, peer, disco); err != nil {
		return nil, err
	}
	// A carrier that restarted kept its keys and port, so nothing says its WireGuard session died with it (Tailscale
	// learns that from a new disco key: ipn/ipnlocal/local.go MarkDevicePeerForHandshake). This flow's first packets
	// ask for a handshake: a live session keeps carrying them, a dead one is replaced within a round trip instead of
	// wireguard-go's 15 s. wireguard-go sends at most one initiation per RekeyTimeout.
	s.lb.sys.Engine.Get().MarkDevicePeerForHandshake(peer)
	conn, err := s.lb.ns.DialContextUDPWithBind(ctx, s.lb.addr, ap)
	if err != nil {
		return nil, err
	}
	return newStallBoundedConn(s.trackFlow(peer, conn)), nil
}

func (s *Server) prepareAuthorizedPeer(ctx context.Context, peer key.NodePublic, disco key.DiscoPublic) error {
	if !s.lb.onMeow(peer, disco) {
		return errors.New("mesh: peer is not admitted")
	}
	var err error
	if s.lb.directContact(peer) {
		err = s.awaitRelayOrDirect(ctx, peer)
	} else {
		err = s.awaitMeow(ctx, peer, nil)
	}
	if err != nil {
		return err
	}
	// An invalidation during the wait removed the admitted peer this flow's packets need; a revoked peer stays refused
	// and keeps no answered handshake (ReplaceAllowedPeers dropped it).
	if !s.lb.onMeow(peer, disco) {
		s.peerReadyMu.Lock()
		delete(s.peerReady, peer)
		s.peerReadyMu.Unlock()
		return errors.New("mesh: peer is not admitted")
	}
	return nil
}

// answerMeow answers a peer's question. One that wants to keep another process of this machine, which lives, is only told so: its session
// and its addresses stay that one's.
func (s *Server) answerMeow(src key.NodePublic, regionID tailcfg.DERPRegionID, question meowPing) {
	lb := s.lb
	if question.left {
		s.peerLeft(src, question)
		return
	}
	mc := lb.sys.MagicSock.Get()
	answer := meowed{nonce: question.nonce, start: s.startID, to: question.start, keep: question.keep}
	if question.keep != s.startID && s.lives(question.keep) {
		if lb.allows(src) {
			diagnosticlog.TryInfo("native underlay session", "stage", "other_process_lives")
			answer.lives = true
			_, _ = mc.SendDERPPacketTo(src, regionID, answer.encode())
		}
		return
	}
	// Only reply once the client is fully added as a peer:
	// "meowed" is the ack that tells the client it can
	// start dialing. Disallowed clients get no reply.
	if !lb.onMeow(src, question.disco) {
		return
	}
	restarted := s.recordPeerStart(src, question.start)
	lb.peerAnsweredAs(src, question.start)
	if restarted {
		lb.forgetPeerPath(src)
	}
	// The peer reached us through regionID, so it is a rendezvous both ends hold: answer it there
	// rather than on the peer's default region, which may be a relay this engine cannot reach
	// (a test Mac 2026-11-05). Tailscale replies on the region it heard a peer from (magicsock
	// derp.go derpRoute, issue 150).
	// A reply route, kept apart from the signed home (magicsock derpRoute vs derpAddr); it expires back to the home.
	_ = lb.setPeerRelayRegion(src, regionID)
	if question.all {
		answer.other = !s.alone()
		answer.yours = !answer.other || lb.sessionState(src) == device.PeerSessionEstablished
	}
	// A question to every process has several answers and the peer takes one: another process's addresses would lead it away again.
	if _, err := mc.SendDERPPacketTo(src, regionID, answer.encode()); err == nil && !question.all {
		// The client's peer map is installed before it sends the meow.
		// Advertise after the acknowledgment on the same DERP route so
		// it can process our endpoints before probing directly.
		lb.advertiseEndpointsTo(src)
	}
}

// meowed handles a peer's answer to our handshake. Only the first answer that echoes the outstanding handshake's
// nonce completes it, and records the region it arrived on: the peer is homed there, so send to it there from now
// on, as magicsock learns a peer's derpRoute from where it was heard (derp.go addDerpPeerRoute). A duplicate, a late
// answer to an earlier handshake, or a second answer from a peer still on two relays does nothing. The region is
// recorded before the dial is released, so its first packets take it. An answer that the process to keep lives, from a newer one,
// only releases the dial, which goes on with the session it has.
func (s *Server) meowed(src key.NodePublic, regionID tailcfg.DERPRegionID, answer meowed) {
	// The waiter is claimed under peerReadyMu and the region set without it: setPeerRelayRegion takes policyMu, which
	// SetPeerContacts and InvalidateAuthorizedPeer hold while they take peerReadyMu (ABBA, review of b6eb2018c).
	s.peerReadyMu.Lock()
	// An open stream decides, not an answer. One asked before the stream to the noted process was there does not say that this one is
	// dead; and a stream that a direct answer let open before any process was noted may be another one's. The question is repeated.
	noted, known := s.peerStarts[src]
	other := known && answer.start != noted && answer.keep != noted && s.connected(src) || !known && !answer.yours && s.hasFlow(src)
	if other && !answer.lives {
		s.peerReadyMu.Unlock()
		diagnosticlog.TryInfo("native underlay session", "stage", "answer_before_stream")
		return
	}
	w := s.peerReady[src]
	if w != nil && w.probe != ([meowNonceLen]byte{}) && answer.nonce == w.probe {
		w.probe = [meowNonceLen]byte{}
		if ack := w.probeAck; ack != nil {
			defer close(ack) // after the reset below: the dial's first packets go to the process that answered
			w.probeAck = nil
		}
		if answer.lives {
			s.peerReadyMu.Unlock()
			diagnosticlog.TryInfo("native underlay session", "stage", "process_kept")
			return
		}
		s.answeredBy(src, regionID, answer)
		return
	}
	if w == nil || w.claimed || answer.nonce != w.nonce {
		s.peerReadyMu.Unlock()
		return
	}
	w.claimed = true
	if answer.lives {
		s.peerReadyMu.Unlock()
		diagnosticlog.TryInfo("native underlay session", "stage", "process_kept")
		close(w.ready)
		return
	}
	s.answeredBy(src, regionID, answer)        // before the dial is released, so its first packets handshake at once
	_ = s.lb.setPeerRelayRegion(src, regionID) // a reply route, not the peer's home; takes policyMu and b.mu: never under peerReadyMu
	// The claimant always releases the dial, even when an invalidation removed the waiter meanwhile: the dial
	// re-checks admission after its wait (prepareAuthorizedPeer). A claimed waiter left open stalled it to its deadline,
	// since awaitMeow puts that same waiter back and later answers skip a claimed one.
	close(w.ready)
}

// answeredBy notes the process that answered a question of this engine. If it is another one than before, or the first, the others hear
// that this engine is not theirs: after a crash it cannot know that it had one of them. It is called with peerReadyMu held and releases it.
func (s *Server) answeredBy(peer key.NodePublic, regionID tailcfg.DERPRegionID, answer meowed) {
	start := answer.start
	_, known := s.peerStarts[peer]
	restarted := s.notePeerStartLocked(peer, start)
	// Until now the other process may have told its addresses too, and an open stream's path must not go there.
	restarted = restarted || !known && answer.other && s.hasFlow(peer)
	s.peerReadyMu.Unlock()
	s.lb.peerAnsweredAs(peer, start)
	if restarted || !known {
		s.sayLeft(peer, regionID, start)
	}
	if restarted {
		s.resetRestartedPeer(peer)
	}
}

// notePeerStartLocked records the start id from an answer to one of our own fresh nonces and reports whether it
// changed. peerReadyMu must be held.
func (s *Server) notePeerStartLocked(peer key.NodePublic, start [meowNonceLen]byte) bool {
	prev, known := s.peerStarts[peer]
	mak.Set(&s.peerStarts, peer, start)
	return known && prev != start
}

// recordPeerStart notes the start id a peer's ping carries, so our own later dial to a peer that only ever dialed us
// can tell it restarted. It never resets: the peer that pings is about to handshake with us, and dropping our end of
// that fresh session would strand it. It reports whether the peer restarted since we last heard its start id.
func (s *Server) recordPeerStart(peer key.NodePublic, start [meowNonceLen]byte) (restarted bool) {
	if start == ([meowNonceLen]byte{}) {
		return false
	}
	s.peerReadyMu.Lock()
	defer s.peerReadyMu.Unlock()
	return s.notePeerStartLocked(peer, start)
}

// resetRestartedPeer drops the WireGuard session held with a peer that restarted with the same keys and port: the
// session died with the old process, and wireguard-go allows a new initiation only 5 s after the last one, so a
// flow could lose QUIC's 1 s handshake (a test VM: 3 of 28 execs right after a target restart lost 1 s with
// MarkDevicePeerForHandshake alone). The next packet re-creates the peer, which handshakes at once, as Tailscale
// resets a peer whose per-start disco key changed (ipn/ipnlocal/local.go:2579, magicsock endpoint.go updateFromNode).
//
// The paths learned of the old process go too: during an update it still answers there. The new one's addresses came with its answer
// and may have been turned away until now (acceptFrom), so it is asked once more.
func (s *Server) resetRestartedPeer(peer key.NodePublic) {
	diagnosticlog.TryInfo("native underlay session", "stage", "peer_restarted")
	s.lb.dropPeerPaths(peer)
	s.lb.resetPeerSession(peer)
	s.askAgain(peer)
}

// resetUnheardPeer drops the WireGuard session held with a peer whose start id this engine never heard, before a new
// handshake's dial sends anything: the session (from the peer dialing us) may have died with a restart since, and no
// answer can tell (a test VM q3-b's first exec to a restarted q3-a lost 1 s that way). Resetting later, on the answer,
// would drop the dial's queued packets once a direct answer released it.
func (s *Server) resetUnheardPeer(peer key.NodePublic) {
	diagnosticlog.TryInfo("native underlay session", "stage", "peer_start_unheard")
	s.lb.resetPeerSession(peer)
}

// meowNonceRead fills a handshake nonce; tests replace it to fail.
var meowNonceRead = rand.Read

// meowFanout reports whether an unanswered handshake also asks on the other relays at this attempt: on attempts 1,
// 2, 4, 8 and 16 (a per-peer exponential backoff), so a long dial to an unreachable peer probes five times, not
// once a second.
func meowFanout(attempt int) bool { return attempt > 0 && attempt&(attempt-1) == 0 && attempt <= 16 }

// awaitMeow sends the meow handshake over the peer's relay region until the peer acknowledges it. sent, when set, is
// called once the first handshake has left (or the relay was found unusable, or no new handshake was needed): a hold
// on its acknowledgment runs from then (awaitRelayOrDirect).
func (s *Server) awaitMeow(ctx context.Context, peer key.NodePublic, sent func()) error {
	if sent == nil {
		sent = func() {}
	}
	sent = sync.OnceFunc(sent)
	s.peerReadyMu.Lock()
	if s.peerReady == nil {
		s.peerReady = make(map[key.NodePublic]*meowWait)
	}
	w := s.peerReady[peer]
	_, heard := s.peerStarts[peer]
	unheard := w == nil && !heard && !s.connected(peer)
	if w == nil {
		w = &meowWait{ready: make(chan struct{})}
		if _, err := meowNonceRead(w.nonce[:]); err != nil {
			// No handshake without a nonce: a zero one would let any stale answer complete it.
			s.peerReadyMu.Unlock()
			return fmt.Errorf("mesh: handshake nonce: %w", err)
		}
		s.peerReady[peer] = w
	}
	nonce := w.nonce
	// Answered already: ask again under a new nonce and wait, bounded, for its answer. The answer carries the peer's
	// start id, so a restart is noticed (and the dead session dropped) before the dial's first packet, and only from a
	// process alive now. One unanswered ping used to pass as acknowledged: a lost ping or answer left the dial on a
	// restarted peer's dead session.
	if w.claimed {
		if w.probeWaiters == 0 || w.probeAck == nil {
			if _, err := meowNonceRead(w.probe[:]); err != nil {
				w.probe = [meowNonceLen]byte{} // no probe: a restart is then left to MarkDevicePeerForHandshake
				s.peerReadyMu.Unlock()
				diagnosticlog.TryInfo("native underlay session", "stage", "meow_probe_skipped")
				return nil
			}
			w.probeAck = make(chan struct{})
		}
		w.probeWaiters++
		nonce, ack := w.probe, w.probeAck
		s.peerReadyMu.Unlock()
		sent()
		defer func() {
			s.peerReadyMu.Lock()
			w.probeWaiters--
			s.peerReadyMu.Unlock()
		}()
		return s.awaitProbe(ctx, peer, nonce, ack)
	}
	s.peerReadyMu.Unlock()
	if unheard {
		s.resetUnheardPeer(peer)
	}
	mc := s.lb.sys.MagicSock.Get()
	var packet []byte
	// send delivers the handshake through region, connecting to it first when this engine has no carrier there: a
	// peer's home is reached where it is, as magicsock opens a peer's home DERP on demand (derp.go
	// derpWriteChanForRegion). Connects are shared by every handshake on this engine (relayConnects).
	send := func(region tailcfg.DERPRegionID) error {
		if err := s.relayConnects.ensure(ctx, region, s.lb.connectRelay); err != nil {
			return err
		}
		return mc.SendDERPPacketToRegion(peer, region, packet)
	}
	var lastSendErr error
	for attempt := 0; ; attempt++ {
		// An invalidation (a refresh, a reset path) deleted this unanswered handshake: keep asking under it, so its
		// answer still completes it; ignoring answers stranded the dial until its deadline (golden G-47 windows
		// 2026-12-17). A handshake that took its place is followed instead.
		s.peerReadyMu.Lock()
		if cur := s.peerReady[peer]; cur == nil {
			s.peerReady[peer] = w
		} else if cur != w {
			w, nonce = cur, cur.nonce
		}
		s.peerReadyMu.Unlock()
		// The newest process first; one that does not answer (it hangs, or its machine crashed and its connection has not timed
		// out yet) does not keep a dial from an older one that does.
		packet = s.question(peer, nonce, attempt >= len(probeRetries))
		// Regional recovery may promote a different rendezvous while bootstrap is
		// waiting for admission. Retry on the current route, not the initial one.
		region := s.lb.peerDERPRegion(peer)
		lastSendErr = send(region)
		diagnosticlog.TryInfo("native underlay session", "stage", "meow_send", "failed", lastSendErr != nil)
		// A connect still in progress (another handshake's) is not an answer about the relay: the hold waits for the
		// handshake to leave. A failed connect or one in its backoff is: the relay is unusable now and a direct answer
		// decides after the hold, as before.
		if !errors.Is(lastSendErr, errRelayConnectBusy) {
			sent()
		}
		if meowFanout(attempt - len(probeRetries) + 1) {
			// Unanswered where the peer was last known: it may have moved to another relay before its new home
			// reached us. Ask on every other relay (at most maxRelayRegions); the answer comes back on the peer's
			// home and is recorded there.
			var probes sync.WaitGroup
			var probed, failed atomic.Int32
			for _, other := range s.lb.relayRegionIDs() {
				if other != region {
					probed.Add(1)
					probes.Go(func() {
						if send(other) != nil {
							failed.Add(1)
						}
					})
				}
			}
			probes.Wait() // each send is bounded by relayConnectTimeout
			diagnosticlog.TryInfo("native underlay session", "stage", "meow_fanout", "attempt", attempt, "regions", probed.Load(), "failed", failed.Load())
		}
		// A send that failed (relay connect held, or in its backoff) is retried after the connect backoff, not a
		// whole second: the dial may already be released by a direct answer, and only this handshake's answer tells
		// a restarted peer's start id before QUIC's 1 s handshake timeout (a test VM q3: a fresh dialer's first send
		// failed, the answer came 1 s later and the exec lost 1 s).
		// The first repeats leave as quickly as a probe's: a crashed peer's new process may be a moment away.
		wait := time.Second
		if attempt < len(probeRetries) {
			wait = probeRetries[attempt]
		}
		if lastSendErr != nil {
			wait = relayConnectBackoff
		}
		select {
		case <-w.ready:
			diagnosticlog.TryInfo("native underlay session", "stage", "meow_acked")
			// The first advertisement in onMeow can arrive before the remote
			// has admitted us. Its acknowledgment proves that admission is now
			// installed, so send our candidates again for direct discovery.
			s.lb.advertiseEndpointsTo(peer)
			return nil
		case <-ctx.Done():
			s.peerReadyMu.Lock()
			if s.peerReady[peer] == w {
				delete(s.peerReady, peer)
			}
			s.peerReadyMu.Unlock()
			return errors.Join(ctx.Err(), lastSendErr)
		case <-time.After(wait):
		}
	}
}

// question is a handshake for peer under nonce, to its newest process or to all: also when a flow is open and its process not known.
func (s *Server) question(peer key.NodePublic, nonce [meowNonceLen]byte, all bool) []byte {
	s.peerReadyMu.Lock()
	_, known := s.peerStarts[peer]
	s.peerReadyMu.Unlock()
	all = all || !known && s.hasFlow(peer)
	return meowPing{node: s.lb.pub, disco: s.lb.sys.MagicSock.Get().DiscoPublicKey(), nonce: nonce, start: s.startID, keep: s.kept(peer), all: all}.encode()
}

// awaitProbe sends a restart probe to an answered peer until it is answered or probeRetries run out. An unanswered
// probe does not fail the dial: the peer answered this engine before and its session may well be alive.
func (s *Server) awaitProbe(ctx context.Context, peer key.NodePublic, nonce [meowNonceLen]byte, ack <-chan struct{}) error {
	mc := s.lb.sys.MagicSock.Get()
	for attempt, wait := range probeRetries {
		packet := s.question(peer, nonce, attempt == len(probeRetries)-1)
		region := s.lb.peerDERPRegion(peer)
		err := s.relayConnects.ensure(ctx, region, s.lb.connectRelay)
		if err == nil {
			err = mc.SendDERPPacketToRegion(peer, region, packet)
		}
		diagnosticlog.TryInfo("native underlay session", "stage", "meow_probe_send", "attempt", attempt, "failed", err != nil)
		select {
		case <-ack:
			diagnosticlog.TryInfo("native underlay session", "stage", "meow_acked", "probe", true)
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
	diagnosticlog.TryInfo("native underlay session", "stage", "meow_probe_unanswered")
	return nil
}

// RestartUnansweredHandshake is what a failed dial leaves behind: the peer, its discovery state and learned paths stay,
// and so does an established WireGuard session (the next flow asks it for a handshake, DialAuthorizedUDP). Only a
// handshake still unanswered is dropped, so the next flow starts a new one at once: wireguard-go repeats an unanswered
// initiation only after RekeyTimeout, 5 s (device/timers.go), and a restarted peer took its session with it. Removing the
// peer instead restarted discovery and WireGuard cold on every attempt, which never converged on a loaded machine.
func (s *Server) RestartUnansweredHandshake(peer key.NodePublic) {
	if s.lb == nil || s.connected(peer) || s.lb.sessionState(peer) == device.PeerSessionEstablished {
		return
	}
	diagnosticlog.TryInfo("native underlay session", "stage", "handshake_restarted")
	s.lb.resetPeerSession(peer)
}

// InvalidateAuthorizedPeer discards one peer's learned endpoints and requires
// the next outbound flow to repeat admission. It leaves unrelated peers and
// the shared engine running.
func (s *Server) InvalidateAuthorizedPeer(peer key.NodePublic) {
	if s.lb == nil {
		return
	}
	s.forgetHeard(peer)
	s.lb.policyMu.Lock()
	defer s.lb.policyMu.Unlock()
	s.invalidateAuthorizedPeerLocked(peer)
}

// invalidateAuthorizedPeerLocked requires the backend policy lock.
func (s *Server) invalidateAuthorizedPeerLocked(peer key.NodePublic) {
	s.peerReadyMu.Lock()
	delete(s.peerReady, peer)
	s.peerReadyMu.Unlock()
	b := s.lb
	b.mu.Lock()
	_, admitted := b.allowedPeers[peer]
	_, present := b.clients[peer]
	if admitted && present {
		b.deleteClientLocked(peer)
		b.updateServerMapLocked()
	}
	b.mu.Unlock()
	if admitted && present {
		b.sys.Engine.Get().SyncDevicePeer(peer)
	}
}

// Close shuts down the server, closing the WireGuard engine and DERP connections.
func (s *Server) Close() error {
	s.closingContext()
	s.backgroundMu.Lock()
	s.stopClosing() // background handshakes stop sending before the engine goes
	s.backgroundMu.Unlock()
	if s.lb == nil {
		return nil // never started
	}
	err := s.lb.Close()
	s.background.Wait()
	s.leaveProcess()
	return err
}

// TailcatAddr returns the tailcat address that clients use to connect to this
// server. It embeds the full DERP region, so clients don't need to
// fetch the DERP map from the network. It must only be called after
// [Server.Start].
func (s *Server) TailcatAddr() Addr {
	return s.lb.tailcatAddr()
}

func newNetstack(logf logger.Logf, sys *tsd.System) (*netstack.Impl, error) {
	return netstack.Create(logf,
		sys.Tun.Get(),
		sys.Engine.Get(),
		sys.MagicSock.Get(),
		sys.Dialer.Get(),
		sys.DNSManager.Get(),
		sys.ProxyMapper(),
	)
}

// listenPort is the engine's fixed UDP port (stable for NAT mappings); tests set 0 so parallel engines share nothing.
var listenPort uint16 = 41642

// createEngine creates the wgengine.Engine with userspace networking.
func createEngine(logf logger.Logf, lb *locoBackend) (err error) {
	sys := &lb.sys
	conf := wgengine.Config{
		ListenPort:             listenPort,
		NetMon:                 sys.NetMon.Get(),
		Dialer:                 sys.Dialer.Get(),
		SetSubsystem:           sys.Set,
		Metrics:                sys.UserMetricsRegistry(),
		HealthTracker:          sys.HealthTracker.Get(),
		EventBus:               sys.Bus.Get(),
		OnDERPRecv:             lb.onDERPRecv,
		DERPAppName:            "paperboat",
		DERPCarrierFactory:     lb.derpCarrierFactory,
		TestOnlyPacketListener: lb.testOnlyPacketListener,
	}

	// Both sides deterministically derive a separate disco key from their
	// node private key. The public disco key, unlike the node key, is safe to
	// expose in direct-path disco frames. Knowing our own disco private key
	// is what lets either side seal the
	// call-me-maybe messages that advertise our UDP endpoints (see
	// locoBackend.advertiseEndpoints).
	conf.ForceDiscoKey = lb.discoPrivate
	netns.SetEnabled(false)
	e, err := wgengine.NewUserspaceEngine(logf, conf)
	if err != nil {
		logf("wgengine.NewUserspaceEngine(tun %q) error: %v", "userspace-networking", err)
		return err
	}
	e.SetPeerSessionStateFunc(func(peer key.NodePublic, info device.PeerSessionInfo) {
		lb.noteSessionState(peer, info.State)
		diagnosticlog.TryInfo("native underlay session", "engine_label", underlayLabel(lb.pub.String()), "peer_label", underlayLabel(peer.String()), "state", int(info.State), "observed_unix_us", time.Now().UnixMicro())
	})
	sys.Set(e)
	sys.NetstackRouter.Set(true)
	return nil
}

func pfxOf(a netip.Addr) netip.Prefix {
	return netip.PrefixFrom(a, a.BitLen())
}
