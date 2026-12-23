package forward

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/libp2p/go-yamux/v5"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
)

type stubPeers struct{}

func (stubPeers) Peers(context.Context) (nodemesh.PeersResponse, error) {
	return nodemesh.PeersResponse{}, nil
}

// stubHolders answers every page with a next page, so a refresh only stops at its page cap; block (when set) holds
// each call until it is closed or the call's context ends.
type stubHolders struct {
	calls atomic.Int64
	block chan struct{}
}

func (s *stubHolders) Holders(ctx context.Context, _ string, _ int) (nodemesh.HoldersResponse, error) {
	s.calls.Add(1)
	if s.block != nil {
		select {
		case <-s.block:
		case <-ctx.Done():
			return nodemesh.HoldersResponse{}, ctx.Err()
		}
	}
	return nodemesh.HoldersResponse{Next: "next"}, nil
}

type stubHeld struct{}

func (stubHeld) Held() []string { return nil }

type stubInjector struct{}

func (stubInjector) Inject(net.Conn, net.Addr) error { return errors.New("not used") }

// internalMesh is a Mesh that is "started" (it has a context) but runs no loops, so a test drives it by hand. Its
// node id sorts after the test peers', so it never dials them on its own.
func internalMesh(t *testing.T, holders HoldersSource, dial func(context.Context, string, string) (net.Conn, error)) *Mesh {
	t.Helper()
	m, err := New(Config{NodeID: "z", Certificate: tls.Certificate{Certificate: [][]byte{{1}}}, Peers: stubPeers{}, Holders: holders,
		Held: stubHeld{}, Injector: stubInjector{}, DialTimeout: 5 * time.Second, OpenTimeout: 5 * time.Second, Dial: dial})
	if err != nil {
		t.Fatal(err)
	}
	m.ctx, m.stop = context.WithCancel(context.Background())
	m.refreshHeld() // Start does this; sendWatch needs a snapshot
	t.Cleanup(func() { m.stop(); m.closeLinks(); m.wg.Wait() })
	return m
}

func testPeer(id string, fill byte, epoch string) nodemesh.Peer {
	digest := make([]byte, 32)
	for i := range digest {
		digest[i] = fill
	}
	return nodemesh.Peer{NodeID: id, Region: "r1", Host: "192.0.2.1", Port: 9000, SPKISHA256: nodemesh.PinFromDigest(digest), ProcessEpoch: epoch}
}

func setPeers(t *testing.T, m *Mesh, peers ...nodemesh.Peer) {
	t.Helper()
	set, err := nodemesh.NewPeerSet(peers)
	if err != nil {
		t.Fatal(err)
	}
	m.applyPeers(m.ctx, set)
}

// testLink is a link for p on a pipe; far is the peer's end of the session.
func testLink(t *testing.T, m *Mesh, p nodemesh.Peer) (*link, *yamux.Session) {
	t.Helper()
	a, b := net.Pipe()
	near, err := yamux.Server(a, m.yamuxConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	far, err := yamux.Client(b, m.yamuxConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = near.Close(); _ = far.Close() })
	return &link{peer: p, sess: near, remote: a.RemoteAddr(), dialer: p.NodeID, started: time.Now()}, far
}

func TestMeshInstallRejectsDroppedPeer(t *testing.T) {
	m := internalMesh(t, &stubHolders{}, nil)
	b := testPeer("b", 1, "e1")
	cases := []struct {
		name string
		now  []nodemesh.Peer // the directory when install runs
		want bool
	}{
		{"still current", []nodemesh.Peer{b}, true},
		{"removed", nil, false},
		{"rekeyed", []nodemesh.Peer{testPeer("b", 2, "e1")}, false},
		{"new process epoch", []nodemesh.Peer{testPeer("b", 1, "e2")}, false},
		{"directory names no epoch", []nodemesh.Peer{testPeer("b", 1, "")}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The handshake started when b was current; the directory moved before install ran.
			setPeers(t, m, b)
			l, _ := testLink(t, m, b)
			setPeers(t, m, c.now...)
			if _, installed := m.install(l); installed != c.want {
				t.Fatalf("install = %v, want %v", installed, c.want)
			}
			if !c.want && !l.sess.IsClosed() {
				t.Fatal("a refused link must be closed")
			}
			if !c.want && m.liveLink("b") != nil {
				t.Fatal("a refused link must not be recorded")
			}
			_ = l.sess.Close()
			setPeers(t, m) // next case starts empty
		})
	}
}

func TestMeshInFlightHandshakeCutWhenPeerRemoved(t *testing.T) {
	b := testPeer("b", 1, "e1")
	for _, c := range []struct {
		name string
		now  []nodemesh.Peer
	}{{"removed", nil}, {"rekeyed", []nodemesh.Peer{testPeer("b", 2, "e1")}}} {
		t.Run(c.name, func(t *testing.T) {
			reached := make(chan struct{})
			// The dial reaches the peer and then stalls, as a slow handshake would, until its context ends.
			m := internalMesh(t, &stubHolders{}, func(ctx context.Context, _, _ string) (net.Conn, error) {
				close(reached)
				<-ctx.Done()
				return nil, ctx.Err()
			})
			setPeers(t, m, b)
			errc := make(chan error, 1)
			go func() { _, err := m.dial(m.ctx, b); errc <- err }()
			<-reached
			setPeers(t, m, c.now...)
			select {
			case err := <-errc:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("dial ended with %v, want a cancellation (not the 5 s dial timeout)", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("the in-flight handshake of a removed peer was not cut")
			}
			if m.ctx.Err() != nil {
				t.Fatal("the mesh itself must keep running")
			}
		})
	}
}

// watchLink installs a link for b and returns the peer's end of its session.
func watchLink(t *testing.T, m *Mesh, b nodemesh.Peer) (*link, *yamux.Session) {
	t.Helper()
	l, far := testLink(t, m, b)
	if _, installed := m.install(l); !installed {
		t.Fatal("install refused a current peer")
	}
	return l, far
}

func TestWatchEndClosesLink(t *testing.T) {
	m := internalMesh(t, &stubHolders{}, nil)
	b := testPeer("b", 1, "")
	setPeers(t, m, b)
	l, far := watchLink(t, m, b)
	st, err := far.OpenStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := writeStreamKind(st, streamWatch); err != nil {
		t.Fatal(err)
	}
	if err := writeWatch(st, nodemesh.WatchSnapshot, []string{"app.example.test"}, true); err != nil {
		t.Fatal(err)
	}
	if err := writeWatch(st, nodemesh.WatchEnd, nil, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "complete watch", func() bool { return m.dir.Complete("b") })
	_ = st.Close() // the watch ends; the session stays open on the peer's side
	select {
	case <-l.sess.CloseChan():
	case <-time.After(5 * time.Second):
		t.Fatal("a watch that ended left its link open, masking the server seed")
	}
	waitFor(t, "names withdrawn", func() bool { return !m.dir.Complete("b") && len(m.Holders("app.example.test")) == 0 })
}

func TestLinkDownKeepsReplacementWatch(t *testing.T) {
	m := internalMesh(t, &stubHolders{}, nil)
	b := testPeer("b", 1, "")
	setPeers(t, m, b)
	old, _ := watchLink(t, m, b)
	_ = old.sess.Close()
	fresh, _ := watchLink(t, m, b) // the replacement installs over the dead link
	waitFor(t, "old link teardown", func() bool { return m.liveLink("b") == fresh })
	snapshot := nodemesh.Watch{Kind: nodemesh.WatchSnapshot, Names: []string{"app.example.test"}}
	if err := m.dir.ApplyWatch(Source{Node: "b"}, snapshot); err != nil {
		t.Fatal(err)
	}
	m.linkDown(old) // the old link's teardown, after the replacement's snapshot
	if !slices.Equal(m.Holders("app.example.test"), []string{"b"}) {
		t.Fatalf("the old link's teardown wiped the replacement's watch: %v", m.Holders("app.example.test"))
	}
	m.linkDown(fresh)
	if len(m.Holders("app.example.test")) != 0 {
		t.Fatal("the current link's teardown must withdraw the peer's names")
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestInstallPerInstance: two processes of a node (an edge swap) keep a link each; two links to the same process
// dialled from both sides at once resolve to the one the lower node id dialled; a dead link's redial is accepted at
// once.
func TestInstallPerInstance(t *testing.T) {
	b := testPeer("b", 1, "") // b < z
	for _, c := range []struct {
		name                     string
		oldDialer, newDialer     string
		oldInstance, newInstance string
		oldDead                  bool
		installed, both          bool
	}{
		{"another process coexists", "b", "b", "p1", "p2", false, true, true},
		{"another process coexists, old was our dial", "z", "z", "p1", "p2", false, true, true},
		{"same process: lower id's link replaces ours", "z", "b", "p1", "p1", false, true, false},
		{"same process: ours loses to the lower id's", "b", "z", "p1", "p1", false, false, false},
		{"same process: peer's redial replaces its half-open link", "b", "b", "p1", "p1", false, true, false},
		{"same process: our redial replaces our half-open link", "z", "z", "p1", "p1", false, true, false},
		{"dead link redialled at once", "b", "z", "p1", "p1", true, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := internalMesh(t, &stubHolders{}, nil)
			setPeers(t, m, b)
			old, _ := testLink(t, m, b)
			old.dialer, old.instance = c.oldDialer, c.oldInstance
			if _, ok := m.install(old); !ok {
				t.Fatal("first link not installed")
			}
			if c.oldDead {
				_ = old.sess.Close()
			}
			l, _ := testLink(t, m, b)
			l.dialer, l.instance = c.newDialer, c.newInstance
			l.started = old.started.Add(time.Millisecond)
			if _, ok := m.install(l); ok != c.installed {
				t.Fatalf("install = %v, want %v", ok, c.installed)
			}
			if c.both {
				if old.sess.IsClosed() || m.liveLink("b") != l || m.Stats().Links != 2 {
					t.Fatal("both processes' links must stay up, the newest first")
				}
				return
			}
			want, loser := old, l
			if c.installed {
				want, loser = l, old
			}
			if m.liveLink("b") != want {
				t.Fatal("the winner must be current")
			}
			// The loser carries no visitor: it drains at once.
			for deadline := time.Now().Add(2 * time.Second); !loser.sess.IsClosed(); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the losing link was not closed")
				}
			}
		})
	}
}

// TestDuplicateLinkDrainsItsVisitors: the losing one of two links to the same process stays open while a visitor
// forwarded over it (either way) is open, then closes. Before, it was closed at once and cut the visitor (EOF), which
// made TestMeshSwapZeroFailedForwards fail about 4 in 100.
func TestDuplicateLinkDrainsItsVisitors(t *testing.T) {
	for _, way := range []string{"inbound", "outbound"} {
		t.Run(way, func(t *testing.T) {
			m := internalMesh(t, &stubHolders{}, nil)
			b := testPeer("b", 1, "") // b < z: b's link wins
			setPeers(t, m, b)
			old, _ := testLink(t, m, b)
			old.dialer, old.instance = "z", "p1"
			if _, ok := m.install(old); !ok {
				t.Fatal("first link not installed")
			}
			visitors := &old.active
			if way == "outbound" {
				visitors = &old.outbound
			}
			visitors.Add(1)
			l, _ := testLink(t, m, b)
			l.dialer, l.instance = "b", "p1"
			if _, ok := m.install(l); !ok {
				t.Fatal("the lower id's link was not installed")
			}
			time.Sleep(200 * time.Millisecond)
			if old.sess.IsClosed() {
				t.Fatal("the losing link was closed under its open visitor")
			}
			visitors.Add(-1)
			for deadline := time.Now().Add(2 * time.Second); !old.sess.IsClosed(); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the losing link was not closed once its visitor ended")
				}
			}
		})
	}
}

// TestHoldingsPerProcess: each process of a node announces its own holdings; a name goes to the newest process that
// holds it, and one process's link ending withdraws only its own names. A new process's empty list does not hide the
// seed while the old process's watch is incomplete.
func TestHoldingsPerProcess(t *testing.T) {
	m := internalMesh(t, &stubHolders{}, nil)
	b := testPeer("b", 1, "")
	setPeers(t, m, b)
	oldP, newP := Source{Node: "b", Instance: "old"}, Source{Node: "b", Instance: "new"}
	m.dir.ApplySeed([]nodemesh.Holder{{Name: "seeded.example.test", NodeIDs: []string{"b"}}})
	for _, w := range []struct {
		src   Source
		names []string
	}{{oldP, []string{"one.example.test", "both.example.test"}}, {newP, []string{"both.example.test"}}} {
		if err := m.dir.ApplyWatch(w.src, nodemesh.Watch{Kind: nodemesh.WatchSnapshot, Names: w.names, More: w.src == oldP}); err != nil {
			t.Fatal(err)
		}
	}
	if h := m.dir.Holders("both.example.test"); len(h) != 2 || h[0].Instance != "new" || h[1].Instance != "old" {
		t.Fatalf("both processes hold it, the newest first: %+v", h)
	}
	if h := m.dir.Holders("one.example.test"); len(h) != 1 || h[0].Instance != "old" {
		t.Fatalf("only the old process holds it: %+v", h)
	}
	if h := m.dir.Holders("seeded.example.test"); len(h) != 1 || h[0].Instance != "" {
		t.Fatalf("the new process's complete list hid the seed while the old one's is incomplete: %+v", h)
	}
	// A refusal from one process speaks only for it: the other process and the seed stay.
	m.dir.Refused("both.example.test", m.dir.Holders("both.example.test")[0])
	if h := m.dir.Holders("both.example.test"); len(h) != 1 || h[0].Instance != "old" {
		t.Fatalf("a refusal from the new process must fall through to the old one: %+v", h)
	}
	if h := m.dir.Holders("seeded.example.test"); len(h) != 1 {
		t.Fatalf("a process's refusal dropped the node's seed entry: %+v", h)
	}
	if err := m.dir.ApplyWatch(newP, nodemesh.Watch{Kind: nodemesh.WatchAdd, Names: []string{"both.example.test"}}); err != nil {
		t.Fatal(err)
	}
	// A draining process (edge swap) sorts after any other holder, even an older one.
	if err := m.dir.ApplyWatch(newP, nodemesh.Watch{Kind: nodemesh.WatchDraining}); err != nil {
		t.Fatal(err)
	}
	if h := m.dir.Holders("both.example.test"); len(h) != 2 || h[0].Instance != "old" || !h[1].Draining {
		t.Fatalf("a draining process must take new forwards last: %+v", h)
	}
	m.dir.DropLink(oldP)
	if h := m.dir.Holders("both.example.test"); len(h) != 1 || h[0].Instance != "new" {
		t.Fatalf("the old process's link ending withdrew the new one's names: %+v", h)
	}
	if len(m.dir.Holders("one.example.test")) != 0 || len(m.dir.Holders("seeded.example.test")) != 0 {
		t.Fatal("the remaining complete list must outrank the seed")
	}
}

// TestReleasedMeshStartsNothing: after Release no link installs and no dial starts, so the old process of a swap
// starts nothing new, while its open link stays up for its streams and forwards.
func TestReleasedMeshStartsNothing(t *testing.T) {
	m := internalMesh(t, &stubHolders{}, func(context.Context, string, string) (net.Conn, error) {
		t.Error("a released mesh dialled")
		return nil, errors.New("no dial")
	})
	b := testPeer("b", 1, "")
	setPeers(t, m, b)
	open, _ := testLink(t, m, b)
	if _, ok := m.install(open); !ok {
		t.Fatal("link not installed")
	}
	m.Release()
	if l, err := m.connect(context.Background(), b); err != nil || l != open {
		t.Fatalf("a released mesh must keep using its open link: %v", err)
	}
	m.mu.Lock()
	delete(m.links, Source{Node: "b"}) // as if the open link had ended: nothing may replace it now
	m.mu.Unlock()
	if _, err := m.connect(context.Background(), b); !errors.Is(err, ErrStopped) {
		t.Fatalf("connect after release: %v", err)
	}
	l, _ := testLink(t, m, b)
	if _, ok := m.install(l); ok {
		t.Fatal("a released mesh installed a link")
	}
	if open.sess.IsClosed() {
		t.Fatal("release closed an open link")
	}
}

// TestStopWaitsForLinksAcceptedDuringStop: a node link accepted while Stop runs is either refused or waited for; no
// goroutine is added once Stop's wait may have begun. Before, Accept checked the context, then Stop cancelled it and
// waited, then Accept added its handshake goroutine: a WaitGroup Add racing its Wait (-race), and Stop returned with
// the handshake still running.
func TestStopWaitsForLinksAcceptedDuringStop(t *testing.T) {
	for range 300 {
		m := internalMesh(t, &stubHolders{}, nil)
		near, far := net.Pipe()
		accepted := make(chan error, 1)
		go func() { accepted <- m.Accept(near) }()
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := m.Stop(stop); err != nil {
			t.Fatal(err)
		}
		cancel()
		if len(m.handshakes) != 0 {
			t.Fatal("Stop returned while an accepted link's handshake was still running")
		}
		if err := <-accepted; err != nil { // refused: still ours to close; taken: Stop waited for it (checked above)
			_ = near.Close()
		}
		_ = far.Close()
	}
}

// TestEmptySnapshotClearsKeptWatch: a replacing link whose process now holds nothing sends an empty snapshot (only
// its end); the list kept from the replaced link is cleared, not left listed.
func TestEmptySnapshotClearsKeptWatch(t *testing.T) {
	m := internalMesh(t, &stubHolders{}, nil)
	b := testPeer("b", 1, "")
	setPeers(t, m, b)
	src := Source{Node: "b", Instance: "p1"}
	for _, w := range []nodemesh.Watch{
		{Kind: nodemesh.WatchSnapshot, Names: []string{"app.example.test"}, More: true}, {Kind: nodemesh.WatchEnd},
		{Kind: nodemesh.WatchEnd}, // the replacing link's empty snapshot
	} {
		if err := m.dir.ApplyWatch(src, w); err != nil {
			t.Fatal(err)
		}
	}
	if len(m.dir.Holders("app.example.test")) != 0 {
		t.Fatal("an empty snapshot left the kept list listed")
	}
}

// TestReplacedLinkKeepsCompleteWatch: a link that replaces another of the same process keeps that process's complete
// name list until its own snapshot replaces it; only a half-sent snapshot is forgotten. Before, every replacement
// dropped the names, and a visitor in the gap skipped that holder (TestForwardAckOnlyAfterAuthority, 5 in 200).
func TestReplacedLinkKeepsCompleteWatch(t *testing.T) {
	for _, partial := range []bool{false, true} {
		m := internalMesh(t, &stubHolders{}, nil)
		b := testPeer("b", 1, "") // b < z: b's link replaces ours
		setPeers(t, m, b)
		old, _ := testLink(t, m, b)
		old.dialer, old.instance = "z", "p1"
		if _, ok := m.install(old); !ok {
			t.Fatal("first link not installed")
		}
		src := Source{Node: "b", Instance: "p1"}
		if err := m.dir.ApplyWatch(src, nodemesh.Watch{Kind: nodemesh.WatchSnapshot, Names: []string{"app.example.test"}, More: partial}); err != nil {
			t.Fatal(err)
		}
		l, _ := testLink(t, m, b)
		l.dialer, l.instance = "b", "p1"
		if _, ok := m.install(l); !ok {
			t.Fatal("the lower id's link was not installed")
		}
		listed := len(m.dir.Holders("app.example.test")) != 0
		if listed == partial {
			t.Fatalf("partial snapshot %v: listed after the replacement = %v", partial, listed)
		}
	}
}

// TestHalfOpenKeptLinkIsProbed: when the peer dials us while we keep our own link to it (ours wins the duplicate
// check), ours is pinged; a half-open one (the peer no longer answers) is closed and withdrawn once its ping fails so
// the peer's next dial is installed. Before, it lived until keepalive noticed (up to 25 s).
func TestHalfOpenKeptLinkIsProbed(t *testing.T) {
	m := internalMesh(t, &stubHolders{}, nil)
	y := testPeer("zz", 1, "") // z < zz: our link wins the duplicate check
	setPeers(t, m, y)
	near, far := net.Pipe()
	go func() { _, _ = io.Copy(io.Discard, far) }() // the peer side is gone: nothing answers
	t.Cleanup(func() { _ = near.Close(); _ = far.Close() })
	sess, err := yamux.Server(near, m.yamuxConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	old := &link{peer: y, sess: sess, remote: near.RemoteAddr(), dialer: "z", instance: "p1", started: time.Now()}
	if _, ok := m.install(old); !ok {
		t.Fatal("our link not installed")
	}
	l, _ := testLink(t, m, y)
	l.dialer, l.instance = "zz", "p1"
	if _, ok := m.install(l); ok {
		t.Fatal("the peer's link must lose to ours")
	}
	// The probe's ping fails within yamux's write timeout (10 s), sooner than keepalive (15 s plus that).
	for deadline := time.Now().Add(13 * time.Second); m.liveLink("zz") == old; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the half-open link was kept")
		}
	}
}

// TestPerPeerStreamCapCountsEveryLinkOfThePeer: MaxStreamsPerPeer bounds a peer node, not one of its links. A peer has
// two links to this node while a duplicate or a replacement is up (both sides dial at start); counted per link, a
// third visitor over the replacement was accepted after two filled the first (TestForwardPerPeerStreamCap, 1 in a
// full CI run).
func TestPerPeerStreamCapCountsEveryLinkOfThePeer(t *testing.T) {
	m := internalMesh(t, &stubHolders{}, nil)
	m.cfg.MaxStreamsPerPeer = 2
	b, c := testPeer("b", 1, ""), testPeer("c", 2, "")
	setPeers(t, m, b, c)
	first, _ := testLink(t, m, b)
	second, _ := testLink(t, m, b)
	other, _ := testLink(t, m, c)
	var held []func()
	for range 2 {
		release, ok := m.admitInbound(first)
		if !ok {
			t.Fatal("a slot under the cap was refused")
		}
		held = append(held, release)
	}
	if _, ok := m.admitInbound(first); ok {
		t.Fatal("a third visitor over the same link was accepted")
	}
	if _, ok := m.admitInbound(second); ok {
		t.Fatal("a third visitor over a second link of the same peer was accepted")
	}
	if release, ok := m.admitInbound(other); !ok {
		t.Fatal("another peer's visitor was refused for b's slots")
	} else {
		release()
	}
	if first.active.Load() != 2 || second.active.Load() != 0 {
		t.Fatalf("link counts first=%d second=%d, want 2 and 0 (a draining link waits on its own)", first.active.Load(), second.active.Load())
	}
	held[0]()
	release, ok := m.admitInbound(second)
	if !ok {
		t.Fatal("a freed slot was not available to the peer's other link")
	}
	release()
	held[1]()
	if first.active.Load() != 0 || second.active.Load() != 0 {
		t.Fatalf("link counts first=%d second=%d after every release", first.active.Load(), second.active.Load())
	}
}

type heldKeys []string

func (h heldKeys) Held() []string { return h }

// keepTCP accepts every injected connection and holds it open until the test ends.
type keepTCP struct{}

func (keepTCP) InjectTCP(net.Conn, nodemesh.EntryPort) error { return nil }

// TestForwardCapSharedAcrossLinksOfOnePeer drives serveForward end to end: with MaxStreamsPerPeer N, a peer that fills
// N slots over one link is refused (busy) for the next visitor over its second link too. Counted per link (#133) the
// second link started from zero and the N+1th visitor was accepted.
func TestForwardCapSharedAcrossLinksOfOnePeer(t *testing.T) {
	key := nodemesh.TCPKey(nodemesh.EntryPort{Entry: "r", Port: 2222})
	m := internalMesh(t, &stubHolders{}, nil)
	m.cfg.MaxStreamsPerPeer = 2
	m.cfg.Held = heldKeys{key}
	m.cfg.TCPInjector = keepTCP{}
	m.refreshHeld()
	b := testPeer("b", 1, "")
	setPeers(t, m, b)
	first, farFirst := testLink(t, m, b)
	second, farSecond := testLink(t, m, b)
	open := func(l *link, far *yamux.Session) string {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			st, err := l.sess.AcceptStream()
			if err != nil {
				return
			}
			m.serveForward(m.ctx, l, st)
		}()
		st, err := far.OpenStream(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		_ = st.SetDeadline(time.Now().Add(5 * time.Second))
		if err := nodemesh.WriteMessage(st, nodemesh.Open{V: 1, Name: key, Visitor: "192.0.2.7:4000", From: "b", Hop: nodemesh.ForwardHop}); err != nil {
			t.Fatal(err)
		}
		var ack nodemesh.OpenAck
		if err := nodemesh.ReadMessage(st, &ack); err != nil {
			t.Fatal(err)
		}
		<-done
		if ack.OK {
			return "ok"
		}
		return ack.Refusal
	}
	for i := range 2 {
		if got := open(first, farFirst); got != "ok" {
			t.Fatalf("visitor %d under the cap: %q", i+1, got)
		}
	}
	if got := open(second, farSecond); got != nodemesh.RefusalBusy {
		t.Fatalf("visitor over the cap on the peer's second link: %q, want %q", got, nodemesh.RefusalBusy)
	}
}
