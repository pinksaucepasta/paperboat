package mesh

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"tailscale.com/envknob"
	"tailscale.com/tailcfg"
	"tailscale.com/tstest/integration"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
	"tailscale.com/wgengine/filter"
)

// A carrier that restarts keeps its keys and its UDP port, so nothing tells a peer that the WireGuard session it holds
// is gone: the peer's next flow went out on dead keys and wireguard-go only re-handshakes 15 s later. QUIC gave up at
// its 1 s handshake idle timeout and a retry got through (a test VM q1-a -> q1-b, 9 of 10 execs right after the target's
// carrier restarted took 1001 ms + retry; asking for a handshake on each new flow still lost 1 s in 3 of 28, since
// wireguard-go allows one initiation per 5 s). The restarted peer's meowed carries a new start id and the client drops
// its dead session at once (Tailscale's per-start disco key), so every first flow right after a restart gets through
// well within QUIC's 1 s handshake timeout, also when the last handshake was under 5 s ago.
func TestNewFlowToARestartedPeerWithUnchangedContactsIsReachedQuickly(t *testing.T) {
	envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "true")
	t.Cleanup(func() { envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "") })
	region := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1").Regions[1]
	clientKey, hostKey := key.NewNode(), key.NewNode()
	clientAddr := netip.MustParseAddr("fd7a:115c:a1e0::40")
	hostAddr := netip.MustParseAddr("fd7a:115c:a1e0::41")
	trace := newFailureTrace(t)
	start := func(k key.NodePrivate, addr netip.Addr, peer key.NodePublic, peerAddr netip.Addr) *Server {
		t.Helper()
		label := "client"
		if k.Equal(hostKey) {
			label = "host"
		}
		return startEchoEngine(t, region, k, addr, peer, peerAddr, trace.logf(label))
	}
	// The signed contacts stay byte-identical across the restart, as for a carrier that rebinds its port.
	contact := map[key.NodePublic][]netip.AddrPort{
		clientKey.Public(): {netip.MustParseAddrPort("192.0.2.20:41641")},
		hostKey.Public():   {netip.MustParseAddrPort("192.0.2.21:41642")},
	}
	contacts := func(to, from *Server) {
		t.Helper()
		c := PeerContact{Disco: from.lb.discoPublic(), Endpoints: contact[from.Key.Public()]}
		if err := to.SetPeerContacts(map[key.NodePublic]PeerContact{from.Key.Public(): c}); err != nil {
			t.Fatal(err)
		}
	}
	client := start(clientKey, clientAddr, hostKey.Public(), hostAddr)
	host := start(hostKey, hostAddr, clientKey.Public(), clientAddr)
	contacts(client, host)
	contacts(host, client)
	echoWithin(t, trace, client, host, 10*time.Second)
	if err := host.Close(); err != nil {
		t.Fatal(err)
	}
	for range 30 {
		host = start(hostKey, hostAddr, clientKey.Public(), clientAddr)
		contacts(host, client)
		echoWithin(t, trace, client, host, time.Second) // the previous echo handshook under 5 s ago
		if err := host.Close(); err != nil {
			t.Fatal(err)
		}
	}
	// The other way round: the host never dialed the client, so it knows the client's start id only from the
	// client's pings. When the client restarts, the host's first flow to it gets through as quickly (a test VM q2-b's
	// first exec to a restarted q2-a lost 1 s while q2-b had only ever been dialed).
	host = start(hostKey, hostAddr, clientKey.Public(), clientAddr)
	contacts(host, client)
	echoWithin(t, trace, client, host, 10*time.Second)
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	client = start(clientKey, clientAddr, hostKey.Public(), hostAddr)
	contacts(client, host)
	echoWithin(t, trace, host, client, time.Second)
}

// echoWithin opens a new flow (the relay handshake may take until the restarted peer is on its relay) and resends
// (as QUIC would) until the echo arrives, failing when it takes longer than limit after the flow opened.
func echoWithin(t *testing.T, trace *failureTrace, from, to *Server, limit time.Duration) {
	t.Helper()
	dialCtx, cancelDial := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancelDial()
	c, err := from.DialAuthorizedUDP(dialCtx, to.Key.Public(), to.lb.discoPublic(), netip.AddrPortFrom(to.Addr(), 443))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	var body [4]byte
	for ctx.Err() == nil {
		trace.logf("test")("echo write %v -> %v", from.Key.Public().ShortString(), to.Key.Public().ShortString())
		if _, err := c.Write([]byte("ping")); err != nil {
			t.Fatal(err)
		}
		_ = c.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		if n, err := c.Read(body[:]); err == nil && string(body[:n]) == "ping" {
			return
		}
	}
	t.Fatalf("restarted peer not reached within %v", limit)
}

// A handshake whose first relay send fails (the region's connect is held or in its backoff) sends again after the
// connect backoff, not a whole second later: on a test VM a fresh dialer's first send failed, the answer with the
// restarted peer's start id came 1 s later, and the exec lost QUIC's 1 s handshake.
func TestHandshakeWhoseFirstSendFailedIsAnsweredWithinOneBackoffStep(t *testing.T) {
	envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "true")
	t.Cleanup(func() { envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "") })
	region := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1").Regions[1]
	clientKey, hostKey := key.NewNode(), key.NewNode()
	clientAddr := netip.MustParseAddr("fd7a:115c:a1e0::50")
	hostAddr := netip.MustParseAddr("fd7a:115c:a1e0::51")
	start := func(k key.NodePrivate, addr netip.Addr, peer key.NodePublic, peerAddr netip.Addr) *Server {
		s := &Server{Key: k, LocalAddr: addr, Region: region, AllowedPeers: map[key.NodePublic]netip.Addr{peer: peerAddr}}
		if err := s.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if err := s.PrepareRelay(ctx, region.RegionID); err != nil {
			t.Fatal(err)
		}
		return s
	}
	client := start(clientKey, clientAddr, hostKey.Public(), hostAddr)
	host := start(hostKey, hostAddr, clientKey.Public(), clientAddr)
	for _, p := range [][2]*Server{{client, host}, {host, client}} {
		c := PeerContact{Disco: p[1].lb.discoPublic()}
		if err := p[0].SetPeerContacts(map[key.NodePublic]PeerContact{p[1].Key.Public(): c}); err != nil {
			t.Fatal(err)
		}
	}
	// The region's last connect failed: the handshake's first send is refused while the backoff runs.
	_ = client.relayConnects.ensure(t.Context(), region.RegionID, func(context.Context, tailcfg.DERPRegionID) error {
		return errors.New("relay down")
	})
	began := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c, err := client.DialAuthorizedUDP(ctx, hostKey.Public(), host.lb.discoPublic(), netip.AddrPortFrom(hostAddr, 443))
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	if took := time.Since(began); took > 800*time.Millisecond {
		t.Fatalf("handshake after a failed first send took %v, want within one backoff step", took)
	}
}

// startEchoEngine starts an engine on region that admits peer and echoes UDP on port 443, and waits until it is on
// its relay, as a device is seconds after its daemon restarts: a meow ping the relay got before then would be lost,
// and with it the new start id.
func startEchoEngine(t *testing.T, region *tailcfg.DERPRegion, k key.NodePrivate, addr netip.Addr, peer key.NodePublic, peerAddr netip.Addr, logf logger.Logf) *Server {
	t.Helper()
	s := &Server{Key: k, LocalAddr: addr, Region: region, AllowedPeers: map[key.NodePublic]netip.Addr{peer: peerAddr},
		Logf: logf, ServedUDPPorts: []filter.PortRange{{First: 443, Last: 443}}, OnUDP: func(uint16) func(ConnPacketConn) {
			return func(c ConnPacketConn) {
				defer c.Close()
				var buffer [64]byte
				for {
					n, err := c.Read(buffer[:])
					if err != nil {
						return
					}
					if _, err := c.Write(buffer[:n]); err != nil {
						return
					}
				}
			}
		}}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := s.PrepareRelay(ctx, region.RegionID); err != nil {
		t.Fatal(err)
	}
	return s
}

// failureTrace keeps the last lines of every engine's log (WireGuard's included) and the test's own writes, with
// their times, and prints them with every goroutine's stack only when the test fails, so a rare failure explains
// itself. It keeps at most failureTraceLines lines.
type failureTrace struct {
	mu    sync.Mutex
	lines []string
}

const failureTraceLines = 4000

func newFailureTrace(t *testing.T) *failureTrace {
	tr := &failureTrace{}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		stacks := make([]byte, 1<<22)
		stacks = stacks[:runtime.Stack(stacks, true)]
		tr.mu.Lock()
		t.Logf("trace (last %d lines):\n%s", len(tr.lines), strings.Join(tr.lines, "\n"))
		tr.mu.Unlock()
		t.Logf("goroutines:\n%s", stacks)
	})
	return tr
}

// seen reports whether a logged line contains text.
func (tr *failureTrace) seen(text string) bool {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	for _, line := range tr.lines {
		if strings.Contains(line, text) {
			return true
		}
	}
	return false
}

func (tr *failureTrace) logf(label string) logger.Logf {
	return func(format string, args ...any) {
		line := time.Now().Format("15:04:05.000000") + " " + label + " " + fmt.Sprintf(format, args...)
		tr.mu.Lock()
		defer tr.mu.Unlock()
		if len(tr.lines) >= failureTraceLines {
			tr.lines = append(tr.lines[:0], tr.lines[failureTraceLines/2:]...)
		}
		tr.lines = append(tr.lines, line)
	}
}

// A new flow to an answered peer asks whether it restarted and waits, bounded, for the answer. That ask went out
// once and the flow went ahead at once as if it were answered, so one lost ping or answer left the flow on a
// restarted peer's dead session (TestNewFlowToARestartedPeerWithUnchangedContactsIsReachedQuickly failed twice on
// macOS CI, the next handshake 1.1 s after the reset). With the first two answers lost, the restart is still noticed
// before the dial returns.
func TestRestartProbeWhoseAnswersAreLostIsAskedAgain(t *testing.T) {
	envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "true")
	t.Cleanup(func() { envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "") })
	region := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1").Regions[1]
	clientKey, hostKey := key.NewNode(), key.NewNode()
	clientAddr := netip.MustParseAddr("fd7a:115c:a1e0::60")
	hostAddr := netip.MustParseAddr("fd7a:115c:a1e0::61")
	trace := newFailureTrace(t)
	client := startEchoEngine(t, region, clientKey, clientAddr, hostKey.Public(), hostAddr, trace.logf("client"))
	host := startEchoEngine(t, region, hostKey, hostAddr, clientKey.Public(), clientAddr, trace.logf("host"))
	echoWithin(t, trace, client, host, 10*time.Second)
	if err := host.Close(); err != nil {
		t.Fatal(err)
	}
	host = startEchoEngine(t, region, hostKey, hostAddr, clientKey.Public(), clientAddr, trace.logf("host2"))
	client.dropMeowed.Store(2)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	began := time.Now()
	c, err := client.DialAuthorizedUDP(ctx, host.Key.Public(), host.lb.discoPublic(), netip.AddrPortFrom(host.Addr(), 443))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	took := time.Since(began)
	client.peerReadyMu.Lock()
	start := client.peerStarts[host.Key.Public()]
	client.peerReadyMu.Unlock()
	if start != host.startID {
		t.Fatalf("dial returned after %v without the restarted peer's start id (dropped answers left: %d)", took, client.dropMeowed.Load())
	}
	if took > time.Second {
		t.Fatalf("dial took %v, want the probe answered within QUIC's 1 s handshake timeout", took)
	}
}

// Close stops a dial's background relay handshake (bounded by backgroundMeow, 30 s) instead of leaving it sending
// for a closed engine.
func TestCloseStopsTheBackgroundHandshake(t *testing.T) {
	envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "true")
	t.Cleanup(func() { envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "") })
	region := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1").Regions[1]
	peer := key.NewNode() // never started: nothing answers
	s := startEchoEngine(t, region, key.NewNode(), netip.MustParseAddr("fd7a:115c:a1e0::62"), peer.Public(),
		netip.MustParseAddr("fd7a:115c:a1e0::63"), logger.Discard)
	contact := PeerContact{Disco: key.NewDisco().Public(), Endpoints: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.30:41641")}}
	if err := s.SetPeerContacts(map[key.NodePublic]PeerContact{peer.Public(): contact}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if c, err := s.DialAuthorizedUDP(ctx, peer.Public(), contact.Disco, netip.AddrPortFrom(netip.MustParseAddr("fd7a:115c:a1e0::63"), 443)); err == nil {
		c.Close()
		t.Fatal("dial to a peer that never answers succeeded")
	}
	if !backgroundHandshakeRunning() {
		t.Fatal("fixture: no background handshake after the dial")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for backgroundHandshakeRunning() {
		if time.Now().After(deadline) {
			t.Fatal("the background handshake kept running after Close")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func backgroundHandshakeRunning() bool {
	stacks := make([]byte, 1<<22)
	return strings.Contains(string(stacks[:runtime.Stack(stacks, true)]), "awaitRelayOrDirect.func")
}

// A restarted peer's new signed endpoints reach this engine just after the peer's first handshake. Dropping the
// WireGuard session for them lost that handshake, and the peer may start another only after wireguard-go's 5 s
// RekeyTimeout: golden G-47 2026-12-17, the target reset 135 ms after a restarted source's initiation and the source's
// exec missed its 5 s. New endpoints update the peer in place; the fresh session carries the next flow at once.
func TestNewEndpointsKeepAFreshSession(t *testing.T) {
	envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "true")
	t.Cleanup(func() { envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "") })
	region := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1").Regions[1]
	clientKey, hostKey := key.NewNode(), key.NewNode()
	clientAddr := netip.MustParseAddr("fd7a:115c:a1e0::70")
	hostAddr := netip.MustParseAddr("fd7a:115c:a1e0::71")
	trace := newFailureTrace(t)
	client := startEchoEngine(t, region, clientKey, clientAddr, hostKey.Public(), hostAddr, trace.logf("client"))
	host := startEchoEngine(t, region, hostKey, hostAddr, clientKey.Public(), clientAddr, trace.logf("host"))
	echoWithin(t, trace, client, host, 5*time.Second) // the client's initiation: its next may leave only 5 s later
	moved := PeerContact{Disco: client.lb.discoPublic(), Endpoints: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.20:41000")}}
	if err := host.SetPeerContacts(map[key.NodePublic]PeerContact{clientKey.Public(): moved}); err != nil {
		t.Fatal(err)
	}
	echoWithin(t, trace, client, host, 2*time.Second)

	// The dialer's idle answered handshake with the moved host is asked again in full: its next dial waits for the
	// answer that tells a restart, not for a direct pong.
	if err := client.SetPeerContacts(map[key.NodePublic]PeerContact{hostKey.Public(): {Disco: host.lb.discoPublic(), Endpoints: moved.Endpoints}}); err != nil {
		t.Fatal(err)
	}
	client.peerReadyMu.Lock()
	kept := client.peerReady[hostKey.Public()] != nil
	client.peerReadyMu.Unlock()
	if kept {
		t.Fatal("the answered handshake with a moved peer was kept: the next dial would skip the restart answer")
	}
	echoWithin(t, trace, client, host, 2*time.Second)
}

// Golden G-47 windows #2 (2026-12-17): a netmap refresh invalidated the peer while the exec's handshake was still
// unanswered. That deleted the handshake's waiter and the admitted peer, every later answer was ignored, and the dial
// waited 7.6 s for nothing until the exec was killed. A handshake invalidated while unanswered keeps asking, its answer
// completes it, and the dial re-admits the peer it needs.
func TestHandshakeInvalidatedWhileUnansweredStillCompletes(t *testing.T) {
	envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "true")
	t.Cleanup(func() { envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "") })
	region := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1").Regions[1]
	clientKey, hostKey := key.NewNode(), key.NewNode()
	clientAddr := netip.MustParseAddr("fd7a:115c:a1e0::72")
	hostAddr := netip.MustParseAddr("fd7a:115c:a1e0::73")
	trace := newFailureTrace(t)
	client := startEchoEngine(t, region, clientKey, clientAddr, hostKey.Public(), hostAddr, trace.logf("client"))
	host := startEchoEngine(t, region, hostKey, hostAddr, clientKey.Public(), clientAddr, trace.logf("host"))
	client.dropMeowed.Store(1) // the first answer is lost: the handshake is unanswered when the peer is invalidated
	invalidated := time.AfterFunc(300*time.Millisecond, func() { client.InvalidateAuthorizedPeer(hostKey.Public()) })
	defer invalidated.Stop()
	started := time.Now()
	echoWithin(t, trace, client, host, 3*time.Second)
	if took := time.Since(started); took > 4*time.Second {
		t.Fatalf("the invalidated handshake took %v; its next answer comes about 1 s after the first", took)
	}
}
