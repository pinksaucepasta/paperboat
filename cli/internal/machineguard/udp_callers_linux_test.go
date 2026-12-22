package machineguard

import (
	"net"
	"net/netip"
	"os"
	"testing"
	"time"
)

// A guard without rules hands the daemon only packets of its own user's programs in its own container.
func TestPacketCallers(t *testing.T) {
	uid := uint32(os.Geteuid())
	server, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := net.Dial("udp4", server.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	from := client.LocalAddr().(*net.UDPAddr).AddrPort()
	ask := func(sockets func(uint16) ([]socketOwner, error), held func(uint32) bool) bool {
		return (&packetCallers{to: server.LocalAddr(), sockets: sockets, held: held}).allow(from)
	}
	if !ask(udpSocketsOn, socketHeldHere) {
		t.Fatal("this process's own packet was refused")
	}
	if ask(udpSocketsOn, func(uint32) bool { return false }) {
		t.Fatal("the same uid outside this container was let in")
	}
	yes := func(uint32) bool { return true }
	owners := func(list ...socketOwner) func(uint16) ([]socketOwner, error) {
		return func(uint16) ([]socketOwner, error) { return list, nil }
	}
	if ask(owners(), yes) {
		t.Fatal("a sender nobody can name was let in")
	}
	if ask(owners(socketOwner{UID: uid + 1, Inode: 7}), yes) {
		t.Fatal("another uid was let in")
	}
	if ask(owners(socketOwner{UID: uid, Inode: 7}, socketOwner{UID: uid + 1, Inode: 8}), yes) {
		t.Fatal("another uid on the same port of another address was let in")
	}
	if !ask(owners(socketOwner{UID: uid, Inode: 7}, socketOwner{UID: uid, Inode: 8}), yes) {
		t.Fatal("two sockets of this user on one port were refused")
	}
	if (&packetCallers{to: server.LocalAddr(), sockets: udpSocketsOn, held: yes}).allow(netip.MustParseAddrPort("192.0.2.1:53")) {
		t.Fatal("a sender off this machine was let in")
	}
}

// Another user who takes over an allowed sender's port is refused once the verdict is old.
func TestPacketCallersLookAgain(t *testing.T) {
	owner := socketOwner{UID: uint32(os.Geteuid()), Inode: 7}
	callers := &packetCallers{to: &net.UDPAddr{}, held: func(uint32) bool { return true },
		sockets: func(uint16) ([]socketOwner, error) { return []socketOwner{owner}, nil }}
	from := netip.MustParseAddrPort("127.0.0.1:4000")
	if !callers.allow(from) {
		t.Fatal("refused at first")
	}
	owner.UID++
	verdict := callers.seen[from]
	verdict.at = time.Now().Add(-packetVerdictFor)
	callers.seen[from] = verdict
	if callers.allow(from) {
		t.Fatal("the port's new owner passes for the old one")
	}
}

// The check is on the path packets take to the daemon.
func TestOwnedPacketsDropsRefusedSenders(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	client, err := net.Dial("udp4", conn.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	asked := 0
	packets := &ownedPackets{conn: conn, release: func() error { return nil }, allow: func(netip.AddrPort) bool { asked++; return asked > 1 }}
	got := make(chan string, 2)
	done := make(chan error, 1)
	go func() { done <- packets.Serve(func(_ netip.AddrPort, payload []byte) { got <- string(payload) }) }()
	for _, text := range []string{"refused", "allowed"} {
		if _, err := client.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case text := <-got:
		if text != "allowed" {
			t.Fatalf("the daemon got %q", text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no packet arrived")
	}
	packets.Close()
	<-done
}
