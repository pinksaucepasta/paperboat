package mesh

import (
	"context"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/relay/derpquic"
	"github.com/tailscale/wireguard-go/device"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/disco"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/tstest/integration"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/types/key"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/types/logger"
)

// openFlow gives s an open flow to peer that has received something.
func openFlow(t *testing.T, s *Server, peer key.NodePublic) *heardConn {
	t.Helper()
	conn, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(netip.MustParseAddrPort("127.0.0.1:0")))
	if err != nil {
		t.Fatal(err)
	}
	flow := s.trackFlow(peer, conn)
	flow.note(nil)
	t.Cleanup(func() { _ = flow.Close() })
	return flow
}

// Over a real relay that reaches only the machine's newer process: a computer with an open stream to the older one keeps it while that
// one lives, however long nothing was heard, and moves with the first question after it ended: closed, killed, or its engine made anew.
// Without an open stream it moves at once. Before, only the time since the stream was last heard decided.
func TestAnOpenStreamKeepsItsProcessExactlyWhileThatLives(t *testing.T) {
	region := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1").Regions[1]
	clientKey, hostKey := key.NewNode(), key.NewNode()
	clientAddr, hostAddr := netip.MustParseAddr("fd7a:115c:a1e0::78"), netip.MustParseAddr("fd7a:115c:a1e0::79")
	host, processes := hostKey.Public(), filepath.Join(t.TempDir(), "processes")
	client := startEchoEngine(t, region, clientKey, clientAddr, host, hostAddr, logger.Discard)
	process := func(number uint32, relay bool) *Server {
		t.Helper()
		s := &Server{Key: hostKey, LocalAddr: hostAddr, AllowedPeers: map[key.NodePublic]netip.Addr{clientKey.Public(): clientAddr}, Process: number, ProcessDir: processes}
		if relay {
			s.Region = region
		}
		if err := s.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		if relay {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if err := s.PrepareRelay(ctx, region.RegionID); err != nil {
				t.Fatal(err)
			}
		}
		return s
	}
	old := process(7, false)
	next := process(8, true)
	asks := func(what string, has, want [meowNonceLen]byte) {
		t.Helper()
		client.recordPeerStart(host, has)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if err := client.prepareAuthorizedPeer(ctx, host, next.lb.discoPublic()); err != nil {
			t.Fatalf("%s: the question got no answer: %v", what, err)
		}
		client.peerReadyMu.Lock()
		got := client.peerStarts[host]
		client.peerReadyMu.Unlock()
		if got != want {
			t.Fatalf("%s: the computer has process %x, want %x", what, got, want)
		}
	}
	asks("no open stream", old.startID, next.startID)
	flow := openFlow(t, client, host)
	client.flowsMu.Lock()
	client.flows[host].heard = time.Now().Add(-time.Hour)
	client.flowsMu.Unlock()
	asks("an open stream", old.startID, old.startID)
	asks("asked again", old.startID, old.startID)

	left := old.startID
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	asks("the old process closed", left, next.startID)
	rebuilt := process(7, false)
	asks("the old process made its engine anew", left, next.startID)
	asks("a stream to that engine", rebuilt.startID, rebuilt.startID)

	killed := newStartID(6) // the system let go of its lock, the file stays
	if err := os.WriteFile(next.processPath(killed), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	asks("the old process was killed", killed, next.startID)
	process(9, false)
	if _, err := os.Stat(next.processPath(killed)); !os.IsNotExist(err) {
		t.Fatalf("the file of a killed process is still there: %v", err)
	}
	if !next.lives(rebuilt.startID) {
		t.Fatal("a new process removed the lock of a living one")
	}
	_ = flow.Close()
}

// A relay reports the process of an open stream gone: the newest one is asked, without a dial, and the stream's session moves only if
// it is dead.
func TestAGoneProcessIsAskedAbout(t *testing.T) {
	region := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1").Regions[1]
	clientKey, hostKey := key.NewNode(), key.NewNode()
	clientAddr, hostAddr := netip.MustParseAddr("fd7a:115c:a1e0::7c"), netip.MustParseAddr("fd7a:115c:a1e0::7d")
	host := hostKey.Public()
	client := startEchoEngine(t, region, clientKey, clientAddr, host, hostAddr, logger.Discard)
	next := startEchoEngine(t, region, hostKey, hostAddr, clientKey.Public(), clientAddr, logger.Discard)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := client.prepareAuthorizedPeer(ctx, host, next.lb.discoPublic()); err != nil {
		t.Fatal(err)
	}
	dead := newStartID(1)
	has := func() [meowNonceLen]byte {
		client.peerReadyMu.Lock()
		defer client.peerReadyMu.Unlock()
		return client.peerStarts[host]
	}
	client.recordPeerStart(host, dead)
	client.processGone(host, dead) // no open stream: the next dial asks
	time.Sleep(300 * time.Millisecond)
	if has() != dead {
		t.Fatal("a peer without an open stream was asked")
	}
	openFlow(t, client, host)
	client.processGone(host, newStartID(1)) // not the one it has
	time.Sleep(300 * time.Millisecond)
	if has() != dead {
		t.Fatal("news of another process moved the session")
	}
	hears := func(what string) {
		t.Helper()
		client.recordPeerStart(host, dead)
		client.processGone(host, dead)
		for deadline := time.Now().Add(5 * time.Second); has() != next.startID; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: the open stream still waits for a dead process", what)
			}
		}
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) { // its background questions end
			client.peerReadyMu.Lock()
			_, asking := client.asking[host]
			client.peerReadyMu.Unlock()
			if !asking {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: the questions do not end", what)
			}
		}
	}
	hears("a machine this engine dialled")
	if err := client.SetPeerContacts(map[key.NodePublic]PeerContact{host: {Disco: next.lb.discoPublic(), Endpoints: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.30:1")}}}); err != nil {
		t.Fatal(err)
	}
	client.peerReadyMu.Lock()
	answered := client.peerReady[host]
	client.peerReadyMu.Unlock()
	if answered != nil {
		t.Fatal("new addresses kept the answered question")
	}
	hears("after new addresses")
	client.peerReadyMu.Lock()
	delete(client.peerReady, host)
	client.peerReadyMu.Unlock()
	hears("a machine that only ever dialled this engine")
}

// What goes over a relay names the process it is for.
func TestEachPacketNamesItsProcess(t *testing.T) {
	peer, start := key.NewNode().Public(), newStartID(3)
	s := &Server{}
	question := meowPing{node: key.NewNode().Public(), disco: key.NewDisco().Public(), start: newStartID(4)}
	everybody := question
	everybody.all = true
	newStart := newStartID(5)
	data := []byte{4, 0, 0, 0, 1}
	if got := s.processOf(peer, data); got != derpquic.NewestProcess {
		t.Fatalf("a peer never heard: %x", got)
	}
	s.recordPeerStart(peer, start)
	for what, c := range map[string]struct {
		packet []byte
		want   derpquic.Process
	}{
		"data":                 {data, start},
		"a question":           {question.encode(), derpquic.NewestProcess},
		"a question to all":    {everybody.encode(), derpquic.AllProcesses},
		"a goodbye":            {meowPing{node: question.node, disco: question.disco, keep: newStart, left: true}.encode(), derpquic.AllProcesses},
		"an answer to another": {meowed{to: question.start}.encode(), question.start},
	} {
		if got := s.processOf(peer, c.packet); got != c.want {
			t.Errorf("%s goes to %x, want %x", what, got, c.want)
		}
	}
	session := make([]byte, device.MessageInitiationSize)
	session[0] = device.MessageInitiationType
	discovery := append([]byte(disco.Magic), make([]byte, 100)...)
	for what, c := range map[string]struct {
		packet []byte
		always bool
	}{"a new session": {session, false}, "discovery": {discovery, false}, "data": {data, true}, "a question": {question.encode(), true}} {
		if !s.acceptFrom(peer, start, c.packet) || s.acceptFrom(peer, newStart, c.packet) != c.always || !s.acceptFrom(key.NewNode().Public(), newStart, c.packet) {
			t.Errorf("%s is read from the wrong process, or not from the right one", what)
		}
	}
}
