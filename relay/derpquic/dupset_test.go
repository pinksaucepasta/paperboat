package derpquic

import (
	"crypto/rand"
	"testing"

	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=keyed-peer-connection-registry
	"tailscale.com/types/key"
)

func alive(c *Client) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.current != nil && c.current.conn.Context().Err() == nil
}

// L15: during an update a machine's old and new runtime worker register the same key with the relay. Before, the
// newer registration ended the older one (code 1), the older fetched a fresh grant and took the route back, and new
// connections timed out while the two fought (macOS device run: relay_admission_denied/restored, generation 18 -> 40).
// Now both stay (Tailscale's dupClientSet): packets for the key go to the newest registration, a member that sends
// becomes the active one (lastWriterIsActive), and when the active one leaves the other is promoted.
func TestTwoConnectionsOfOneKeyBothStayAndTheActiveOneGetsTraffic(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	ka, kb := key.NewNode().Public(), key.NewNode().Public()
	ca, cb := certificate(t), certificate(t)
	ga, gb := f.grant(ka, ca, "a"), f.grant(kb, cb, "b")
	pairScopes(&ga, &gb)
	a := f.client(address, ca, ga)
	connect(t, a)
	old := f.client(address, cb, gb)
	connect(t, old)
	gb.Generation = 2 // the next worker's grant: the endpoint's generation moved on
	next := f.client(address, cb, gb)
	connect(t, next)

	data := make([]byte, 200)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	data[0] = 4
	if err := a.Send(kb, data); err != nil {
		t.Fatal(err)
	}
	receive(t, next, ka, data) // the newest registration is active
	if !alive(old) {
		t.Fatal("the older registration of the key was ended")
	}

	reply := []byte("old worker's session")
	if err := old.SendControl(ka, reply); err != nil {
		t.Fatal(err)
	}
	receive(t, a, kb, reply)
	if err := a.Send(kb, data); err != nil {
		t.Fatal(err)
	}
	receive(t, old, ka, data) // the last writer is active

	if err := next.SendControl(ka, reply); err != nil {
		t.Fatal(err)
	}
	receive(t, a, kb, reply)
	next.Close()
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.dups[routeKey(kb, [32]byte{})] == nil })
	if err := a.Send(kb, data); err != nil {
		t.Fatal(err)
	}
	receive(t, old, ka, data) // the active one left: the other is promoted
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.peers) != 2 {
		t.Fatalf("%d routes registered, want 2", len(s.peers))
	}
}

// The set of one key is bounded: past maxRouteConnections the oldest registration is ended.
func TestConnectionsOfOneKeyAreCapped(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	k := key.NewNode().Public()
	cert := certificate(t)
	g := f.grant(k, cert, "b")
	var clients []*Client
	for i := range maxRouteConnections + 1 {
		g.Generation = uint64(i + 1)
		c := f.client(address, cert, g)
		connect(t, c)
		clients = append(clients, c)
	}
	eventually(t, func() bool { return !alive(clients[0]) })
	for _, c := range clients[1:] {
		if !alive(c) {
			t.Fatal("a registration under the cap was ended")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if d := s.dups[routeKey(k, [32]byte{})]; d == nil || len(d.members) != maxRouteConnections {
		t.Fatalf("set %+v, want %d members", d, maxRouteConnections)
	}
}
