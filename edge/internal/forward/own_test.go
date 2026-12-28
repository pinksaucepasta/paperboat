package forward_test

import (
	"context"
	"net"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/forward"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
)

// ownNode is a customer's edge: only the server says who holds what, and it hears that rarely, so a test sees what a visitor causes.
func (c trio) ownNode(t *testing.T, id string, tcp forward.TCPInjector) *node {
	n := c.node(t, id)
	n.cfg = func(cfg *forward.Config) { cfg.ByWorkspace, cfg.SeedInterval, cfg.TCPInjector = true, time.Hour, tcp }
	return n
}

// shares is n as a peer that serves workspaces too.
func (n *node) shares(workspaces ...string) nodemesh.Peer {
	p := n.peer()
	p.Workspaces = workspaces
	return p
}

func linked(t *testing.T, a, b *node) {
	t.Helper()
	eventually(t, a.id+" and "+b.id+" to link", func() bool { return a.mesh.Stats().Links > 0 && b.mesh.Stats().Links > 0 })
}

// Three edges of one workspace, a machine connected to two: a visitor on the third is served, over HTTPS and on a TCP port, also for a
// name that is newer than what the edge was last told, and when one of the two holders is gone.
func TestOwnEdgesForwardForTheirWorkspace(t *testing.T) {
	c := newTrio(t)
	echo := &echoTCP{ports: make(chan nodemesh.EntryPort, 4)}
	a, b, third := c.ownNode(t, "own-a", echo), c.ownNode(t, "own-b", echo), c.ownNode(t, "own-c", nil)
	all := []*node{a, b, third}
	port := nodemesh.EntryPort{Entry: "own-0123", Port: 24567}
	for _, n := range all {
		n.src.setOwned("w1", nodemesh.TCPKey(port), a.id, b.id)
		var peers []nodemesh.Peer
		for _, other := range all {
			if other != n {
				peers = append(peers, other.shares("w1"))
			}
		}
		n.src.setPeers(peers...)
	}
	for _, n := range []*node{a, b} {
		n.held.put(appName, nodemesh.TCPKey(port))
	}
	for _, n := range all {
		n.start()
	}
	eventually(t, "the edges to link", func() bool { return third.mesh.Stats().Links == 2 && len(third.mesh.TCPPorts()) == 1 })

	for _, n := range all { // the tunnel is made now: nobody has been told
		n.src.setOwned("w1", appName, a.id, b.id)
	}
	if status, body, _, err := visit(t, third, appName, c.holder.pool); err != nil || status != 200 || !strings.Contains(body, "holder=own-a") {
		t.Fatalf("a visitor on the third edge: %d %q %v", status, body, err)
	}
	server, client := tcpPair(t)
	defer client.Close()
	go func() {
		_ = third.mesh.Forward(context.Background(), server, nodemesh.TCPKey(port))
		_ = server.Close()
	}()
	if err := echoOnce(client, "ping"); err != nil {
		t.Fatalf("a TCP visitor on the third edge: %v", err)
	}

	a.held.drop(appName) // the machine left it; the server's word is older
	if status, body, _, err := visit(t, third, appName, c.holder.pool); err != nil || status != 200 || !strings.Contains(body, "holder=own-b") {
		t.Fatalf("after one holder is gone: %d %q %v", status, body, err)
	}
}

// A shared edge that also serves another workspace may bring a visitor only for the workspace both serve, whatever it believes itself: the
// holder goes by what the server told the holder. The control at the end has the server say both serve it.
func TestOwnEdgeRefusesAForgedForward(t *testing.T) {
	c := newTrio(t)
	const secret = "app2.example.test"
	udp, tcp := nodemesh.EntryPort{Entry: "own-4567", Port: 24568}, nodemesh.EntryPort{Entry: "own-4567", Port: 24569}
	keys := []string{secret, nodemesh.UDPKey(udp), nodemesh.TCPKey(tcp)}
	echo := &echoTCP{ports: make(chan nodemesh.EntryPort, 4)}
	holder, forger := c.ownNode(t, "own-a", echo), c.ownNode(t, "own-b", nil)
	datagrams := &echoUDP{}
	inner := holder.cfg
	holder.cfg = func(cfg *forward.Config) { inner(cfg); cfg.UDPInjector = datagrams }
	holder.held.put(append(keys, appName)...)
	holder.src.setPeers(forger.shares("w1"))
	forger.src.setPeers(holder.shares("w1", "w2")) // a lie to itself
	for _, n := range []*node{holder, forger} {
		n.src.setOwned("w1", appName, holder.id)
		for _, key := range keys {
			n.src.setOwned("w2", key, holder.id)
		}
	}
	holder.start()
	forger.start()
	linked(t, holder, forger)
	eventually(t, "the forger to be told the names", func() bool { return holdersOf(forger, secret) == "own-a" })

	attempt := func() (web, raw, packets bool) {
		_, body, _, err := visit(t, forger, secret, c.holder.pool)
		web = err == nil && strings.Contains(body, "holder=own-a")
		server, client := tcpPair(t)
		_ = client.SetDeadline(time.Now().Add(5 * time.Second))
		go func() {
			_ = forger.mesh.Forward(context.Background(), server, nodemesh.TCPKey(tcp))
			_ = server.Close()
		}()
		raw = echoOnce(client, "ping") == nil
		_ = client.Close()
		channel, err := forger.mesh.ForwardUDP(t.Context(), udp, nil, func(netip.AddrPort, []byte) {})
		if packets = err == nil; packets {
			_ = channel.Close()
		}
		return web, raw, packets
	}
	if web, raw, packets := attempt(); web || raw || packets || holder.mesh.Stats().Accepted != 0 {
		t.Fatalf("a visitor for a workspace the bringing edge does not serve was taken: https=%v tcp=%v udp=%v", web, raw, packets)
	}
	if status, _, _, err := visit(t, forger, appName, c.holder.pool); err != nil || status != 200 {
		t.Fatalf("the shared workspace's own visitor: %d %v", status, err)
	}
	holder.src.setPeers(forger.shares("w1", "w2"))
	time.Sleep(200 * time.Millisecond) // the holder's next peer refresh
	for _, key := range keys {
		forger.src.setOwned("w2", key, holder.id)
	}
	forger.mesh.Refresh(t.Context()) // the refusals made it forget the holder
	if web, raw, packets := attempt(); !web || !raw || !packets {
		t.Fatalf("control, both serve the workspace: https=%v tcp=%v udp=%v", web, raw, packets)
	}
}

// An own edge takes no peer's word for what it holds, and tells none what it holds itself.
func TestOwnEdgesTellEachOtherNoNames(t *testing.T) {
	c := newTrio(t)
	own, claims := c.ownNode(t, "own-a", nil), c.node(t, "own-b") // claims runs as Paperboat's edges do and announces its names
	own.held.put("app2.example.test")
	claims.held.put(appName)
	own.src.setPeers(claims.shares("w1"))
	claims.src.setPeers(own.shares("w1"))
	own.start()
	claims.start()
	for _, n := range []*node{own, claims} { // each has tried its link: what comes over it ends it again
		select {
		case <-n.mesh.Linked():
		case <-time.After(10 * time.Second):
			t.Fatal("no link was tried")
		}
	}
	for range 20 {
		if got := holdersOf(own, appName) + holdersOf(claims, "app2.example.test"); got != "" {
			t.Fatalf("a name was learned over the link from %s", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, _, _, err := visit(t, own, appName, c.holder.pool); err == nil {
		t.Fatal("a visitor was sent to an edge that only claims the name")
	}
}

// A wildcard of one workspace covers a name of another on an edge both use. Until the server has told the edge whose the exact name is,
// the wildcard's mark does not stand for it.
func TestOwnEdgeTakesNoWildcardMarkForANameItHolds(t *testing.T) {
	c := newTrio(t)
	const other, wildcard = "app2.example.test", "*.example.test"
	holder, peer := c.ownNode(t, "own-a", nil), c.ownNode(t, "own-b", nil)
	holder.held.put(other, wildcard)
	holder.src.setPeers(peer.shares("w1"))
	peer.src.setPeers(holder.shares("w1"))
	for _, n := range []*node{holder, peer} {
		n.src.setOwned("w1", wildcard, holder.id)
	}
	holder.start()
	peer.start()
	linked(t, holder, peer)
	eventually(t, "the peer to be told the wildcard", func() bool { return holdersOf(peer, other) == "own-a" })
	if _, body, _, err := visit(t, peer, other, c.holder.pool); err == nil && strings.Contains(body, "holder=own-a") {
		t.Fatal("a visitor for another workspace's name came in under the wildcard's workspace")
	}
	if n := holder.mesh.Stats().Accepted; n != 0 {
		t.Fatalf("accepted %d", n)
	}
	holder.src.setOwned("w1", other, holder.id) // control: the server says it is the same workspace's
	eventually(t, "the name to be served once the server says whose it is", func() bool {
		_, body, _, err := visit(t, peer, other, c.holder.pool)
		return err == nil && strings.Contains(body, "holder=own-a")
	})
}

// An open forward ends when the two edges no longer both serve its workspace, though they stay linked for another.
func TestOpenForwardEndsWithTheSharedWorkspace(t *testing.T) {
	c := newTrio(t)
	echo := &echoTCP{ports: make(chan nodemesh.EntryPort, 4)}
	holder, peer := c.ownNode(t, "own-a", echo), c.ownNode(t, "own-b", nil)
	kept, left := nodemesh.EntryPort{Entry: "own-0123", Port: 24571}, nodemesh.EntryPort{Entry: "own-4567", Port: 24572}
	holder.held.put(nodemesh.TCPKey(kept), nodemesh.TCPKey(left))
	holder.src.setPeers(peer.shares("w1", "w2"))
	peer.src.setPeers(holder.shares("w1", "w2"))
	for _, n := range []*node{holder, peer} {
		n.src.setOwned("w1", nodemesh.TCPKey(kept), holder.id)
		n.src.setOwned("w2", nodemesh.TCPKey(left), holder.id)
	}
	holder.start()
	peer.start()
	linked(t, holder, peer)
	eventually(t, "the peer to be told the ports", func() bool { return len(peer.mesh.TCPPorts()) == 2 })
	open := func(port nodemesh.EntryPort) net.Conn {
		server, client := tcpPair(t)
		t.Cleanup(func() { _ = client.Close() })
		go func() {
			_ = peer.mesh.Forward(context.Background(), server, nodemesh.TCPKey(port))
			_ = server.Close()
		}()
		if err := echoOnce(client, "ping"); err != nil {
			t.Fatal(err)
		}
		return client
	}
	stays, ends := open(kept), open(left)
	holder.src.setPeers(peer.shares("w1"))
	_ = ends.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := ends.Read(make([]byte, 1)); err == nil || os.IsTimeout(err) {
		t.Fatalf("the forward of the workspace the peer left is still open: %v", err)
	}
	if err := echoOnce(stays, "ping"); err != nil {
		t.Fatalf("the other workspace's forward ended too: %v", err)
	}
}
