package quicforward

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/forward"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
	"github.com/quic-go/quic-go"
)

const name = "app.example.test"

// firstFlight is what a QUIC client sends first.
func firstFlight(t *testing.T, version quic.Version) [][]byte {
	t.Helper()
	server, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		_, _ = quic.DialAddr(ctx, server.LocalAddr().String(), &tls.Config{ServerName: name, NextProtos: []string{"h3"}}, &quic.Config{Versions: []quic.Version{version}})
	}()
	var flight [][]byte
	_ = server.SetReadDeadline(time.Now().Add(5 * time.Second))
	for len(flight) < 2 { // Go's post-quantum ClientHello takes two
		b := make([]byte, 2048)
		n, err := server.Read(b)
		if err != nil {
			t.Fatal(err)
		}
		flight = append(flight, b[:n])
	}
	return flight
}

var errRead = errors.New("read")

func serverName(record []byte) (host string, err error) {
	client, server := net.Pipe()
	defer server.Close()
	go func() { _, _ = client.Write(record); _ = client.Close() }()
	err = tls.Server(server, &tls.Config{GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		host = hello.ServerName
		return nil, errRead
	}}).Handshake()
	if errors.Is(err, errRead) {
		err = nil
	}
	return host, err
}

func TestHelloSplitOverPackets(t *testing.T) {
	for _, version := range []quic.Version{quic.Version1, quic.Version2} {
		flight := firstFlight(t, version)
		for _, order := range [][]int{{0, 1}, {1, 0}, {0, 0, 1}} {
			var frames []cryptoFrame
			for i, n := range order {
				found, err := initialFrames(flight[n])
				if err != nil {
					t.Fatalf("version %v: %v", version, err)
				}
				frames = append(frames, found...)
				if record := helloRecord(frames); (record != nil) != (i == len(order)-1) {
					t.Fatalf("version %v, order %v: complete=%v after packet %d", version, order, record != nil, i)
				}
			}
			if host, err := serverName(helloRecord(frames)); err != nil || host != name {
				t.Fatalf("version %v, order %v: %q %v", version, order, host, err)
			}
		}
		// Every damaged packet is refused, never read past its end.
		for i := range flight[0] {
			damaged := bytes.Clone(flight[0])
			damaged[i] ^= 0x55
			_, _ = initialFrames(damaged)
			_, _ = initialFrames(flight[0][:i])
		}
	}
}

// openingMesh does not finish opening a channel while the test runs.
type openingMesh struct {
	hosts chan string
	test  context.Context
}

func (openingMesh) QUICHolders(string) []forward.Source {
	return []forward.Source{{Node: "holder"}}
}

func (m openingMesh) ForwardQUIC(_ context.Context, host string, _, _ []byte, _ udpflow.Handler) (*udpflow.Channel, forward.Source, error) {
	m.hosts <- host
	<-m.test.Done()
	return nil, forward.Source{}, m.test.Err()
}

func testConn(t *testing.T) (*Conn, openingMesh) {
	t.Helper()
	socket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	mesh := openingMesh{hosts: make(chan string, 8), test: t.Context()}
	c, err := New(socket, Config{Mesh: mesh, ServerName: serverName, Elsewhere: func(host string) bool { return host == name }})
	if err != nil {
		t.Fatal(err)
	}
	c.stop() // the test sweeps
	t.Cleanup(func() { _ = c.Close() })
	return c, mesh
}

func from(port int) *net.UDPAddr { return &net.UDPAddr{IP: net.IPv4(192, 0, 2, 7), Port: port} }

func TestUnfinishedHellosAreBounded(t *testing.T) {
	c, mesh := testConn(t)
	flight := firstFlight(t, quic.Version1)
	for i := range maxPending {
		if !c.take(packet{data: flight[0], addr: from(1000 + i)}) {
			t.Fatalf("client %d was not held", i)
		}
	}
	if !c.take(packet{data: flight[1], addr: from(1000)}) || c.pending != maxPending-1 {
		t.Fatal("a complete hello was not passed on")
	}
	if host := <-mesh.hosts; host != name {
		t.Fatalf("opened %q", host)
	}
	// The same connection again, and the other clients: one channel for the name.
	for i := range 3 {
		if !c.take(packet{data: flight[1], addr: from(1000 + i)}) {
			t.Fatal("not passed on")
		}
	}
	if len(c.marks) != 1 {
		t.Fatalf("%d channels for one name", len(c.marks))
	}
	c.mu.Lock()
	queued := len(c.hosts[name].queue)
	c.mu.Unlock()
	if queued != 7 { // three clients with two packets each, and one that came twice
		t.Fatalf("%d packets wait for the channel", queued)
	}
	c.sweep(time.Now().Add(2 * pendingFor))
	if c.pending != 0 {
		t.Fatalf("%d hellos are still held", c.pending)
	}
	// When all places are taken a new client gets one, so half-sent hellos lock nobody out.
	for i := range maxPending + 100 {
		if !c.take(packet{data: flight[0], addr: from(20000 + i)}) {
			t.Fatalf("client %d was not held", i)
		}
	}
	if c.pending != maxPending {
		t.Fatalf("%d hellos are held, want %d", c.pending, maxPending)
	}
	if last := from(20000 + maxPending + 99); !c.take(packet{data: flight[1], addr: last}) || c.pending != maxPending-1 {
		t.Fatal("the newest client's complete hello was not passed on")
	}
}

// The table of decided connections has its bound for a hello in two packets too.
func TestDecidedConnectionsAreBounded(t *testing.T) {
	c, _ := testConn(t)
	for i := range maxFirst - 1 {
		c.first[firstKey{id: fmt.Sprint(i)}] = &firstPackets{at: time.Now(), decided: true}
	}
	flight := firstFlight(t, quic.Version1)
	for i := range 5 {
		if !c.take(packet{data: flight[0], addr: from(1000 + i)}) || !c.take(packet{data: flight[1], addr: from(1000 + i)}) {
			t.Fatalf("client %d was not passed on", i)
		}
	}
	if len(c.first) >= maxFirst || c.pending != 0 {
		t.Fatalf("%d connections are remembered, %d pending", len(c.first), c.pending)
	}
}

func TestPacketsForThisEdgeStayHere(t *testing.T) {
	c, _ := testConn(t)
	c.cfg.Elsewhere = func(string) bool { return false }
	flight := firstFlight(t, quic.Version1)
	if !c.take(packet{data: flight[0], addr: from(1)}) || c.take(packet{data: flight[1], addr: from(1)}) {
		t.Fatal("the packet that tells the name must stay here")
	}
	if len(c.replay) != 1 || !bytes.Equal(c.replay[0].data, flight[0]) {
		t.Fatal("the held packet was lost")
	}
	if c.take(packet{data: flight[0], addr: from(1)}) {
		t.Fatal("a repeated packet was held again")
	}
	for _, data := range [][]byte{nil, {0x40}, bytes.Repeat([]byte{0x40}, 40), bytes.Repeat([]byte{0xc0}, 40), slices.Concat([]byte{0xc0, 0, 0, 0, 1, 8}, make([]byte, 40))} {
		if c.take(packet{data: data, addr: from(2)}) {
			t.Fatalf("took %x", data)
		}
	}
}

func TestRepliesToAnUnprovenAddressAreBounded(t *testing.T) {
	cs, r, now := clients{}, &route{}, time.Now()
	client := netip.MustParseAddrPort("192.0.2.7:443")
	if _, ok := cs.reply(client, r, 1, now); ok {
		t.Fatal("a reply to an address that sent nothing")
	}
	first := packet{data: make([]byte, 1200)}
	cs.received(client, r, first, false, now)
	for range amplification {
		if _, ok := cs.reply(client, r, 1200, now); !ok {
			t.Fatal("the allowed bytes were refused")
		}
	}
	cs.received(client, r, packet{}, false, now)
	if _, ok := cs.reply(client, r, 1, now); ok {
		t.Fatal("more than three times the bytes of an unproven address")
	}
	cs.received(client, r, packet{data: make([]byte, 40)}, true, now)
	if _, ok := cs.reply(client, r, 100_000, now); !ok {
		t.Fatal("a proven address is still limited")
	}
	if _, ok := cs.reply(client, &route{host: "other"}, 1, now); ok {
		t.Fatal("another name's holder answered this client")
	}
	for i := range maxClients + 10 {
		cs.received(netip.AddrPortFrom(netip.AddrFrom4([4]byte{198, 18, byte(i >> 16), byte(i >> 8)}), uint16(i%256+1)), r, first, false, now)
	}
	if len(cs) != maxClients || cs[clientKey{client, r}] == nil {
		t.Fatalf("%d clients, the proven one kept: %v", len(cs), cs[clientKey{client, r}] != nil)
	}
	cs.expire(now.Add(newFor + time.Second))
	if len(cs) != 1 {
		t.Fatalf("%d clients after the unproven ones expired", len(cs))
	}
}

func TestIDsCarryTheMarkUnseen(t *testing.T) {
	key, m := bytes.Repeat([]byte{7}, aes.BlockSize), []byte("12345678")
	ids, err := NewIDs(key, m)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := ids.GenerateConnectionID()
	b, _ := ids.GenerateConnectionID()
	if bytes.Equal(a.Bytes()[:markSize], b.Bytes()[:markSize]) {
		t.Fatal("two IDs of one channel look alike")
	}
	if got := markOf(ids.block, a.Bytes()); got != mark(m) || markOf(ids.block, b.Bytes()) != got {
		t.Fatalf("mark %x", got)
	}
	if _, err := NewIDs(key[:5], m); err == nil {
		t.Fatal("a short key was taken")
	}
}
