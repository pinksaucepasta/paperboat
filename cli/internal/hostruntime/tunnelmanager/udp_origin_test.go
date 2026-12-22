package tunnelmanager

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hoststate"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
)

// udpService answers each packet with the address it saw and the packet.
func udpService(t *testing.T, address string) (port uint16) {
	t.Helper()
	conn, err := net.ListenPacket("udp", address)
	if err != nil {
		t.Skipf("listen on %s: %v", address, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		b := make([]byte, 65536)
		for {
			n, from, err := conn.ReadFrom(b)
			if err != nil {
				return
			}
			_, _ = conn.WriteTo(append([]byte(from.String()+"|"), b[:n]...), from)
		}
	}()
	return uint16(conn.LocalAddr().(*net.UDPAddr).Port)
}

func udpRoute(origin string) hoststate.TunnelConfigRoute {
	return hoststate.TunnelConfigRoute{ID: "route_udp", Protocol: "udp", OriginScheme: "udp", OriginAddress: origin, ConnectTimeoutMs: 1000, IdleTimeoutMs: 60_000, DesiredState: "active"}
}

type udpReply struct {
	client  netip.AddrPort
	payload string
}

// edgeSide opens a channel as the edge named edge does.
func edgeSide(t *testing.T, origins *UDPOrigins, edge string, route hoststate.TunnelConfigRoute) (*udpflow.Channel, chan udpReply) {
	t.Helper()
	near, far := net.Pipe()
	id := udpflow.IDOf(edge)
	replies := make(chan udpReply, 4096)
	go func() {
		if err := origins.serve(t.Context(), far, nil, edge, id, route); err != nil {
			_ = far.Close()
		}
	}()
	_ = near.SetDeadline(time.Now().Add(5 * time.Second))
	channel, err := udpflow.Open(near, nil, id, func(client netip.AddrPort, payload []byte) {
		replies <- udpReply{client, string(payload)}
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = near.SetDeadline(time.Time{})
	t.Cleanup(func() { _ = channel.Close() })
	return channel, replies
}

func nextReply(t *testing.T, replies chan udpReply) udpReply {
	t.Helper()
	select {
	case r := <-replies:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("no answer from the service")
		return udpReply{}
	}
}

func seenAs(r udpReply) string {
	address, _, _ := bytes.Cut([]byte(r.payload), []byte("|"))
	return string(address)
}

// The service must see one address per client, and the same one after the machine reconnected or another edge took over.
func TestUDPClientKeepsItsLocalAddressAcrossCarriers(t *testing.T) {
	origins := &UDPOrigins{}
	t.Cleanup(func() { origins.Keep(nil) })
	route := udpRoute("localhost:" + strconv.Itoa(int(udpService(t, "127.0.0.1:0"))))
	a, b := netip.MustParseAddrPort("192.0.2.1:1000"), netip.MustParseAddrPort("192.0.2.1:1001")

	first, replies := edgeSide(t, origins, "edge-1", route)
	first.Send(a, []byte("a"))
	ra := nextReply(t, replies)
	first.Send(b, []byte("b"))
	rb := nextReply(t, replies)
	if ra.client != a || rb.client != b || seenAs(ra) == seenAs(rb) {
		t.Fatalf("clients are not kept apart: %+v %+v", ra, rb)
	}
	_ = first.Close()
	for _, edge := range []string{"edge-1", "edge-2"} {
		channel, replies := edgeSide(t, origins, edge, route)
		channel.Send(a, []byte("again"))
		if r := nextReply(t, replies); r.client != a || seenAs(r) != seenAs(ra) {
			t.Fatalf("over %s the service saw %s, before %s", edge, seenAs(r), seenAs(ra))
		}
	}
	// A changed target drops the sockets; the same configuration does not.
	origins.Keep(map[string]hoststate.TunnelConfigRoute{route.ID: route})
	if origins.clients != 2 {
		t.Fatalf("%d sockets, want 2", origins.clients)
	}
	origins.Keep(map[string]hoststate.TunnelConfigRoute{route.ID: udpRoute("127.0.0.1:9")})
	if origins.clients != 0 {
		t.Fatalf("%d sockets stayed after the target changed", origins.clients)
	}
}

// What the service sends by itself after a reconnect reaches the client over the same edge's new channel.
func TestUDPServicePushFollowsTheEdgesNewChannel(t *testing.T) {
	service, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	origins := &UDPOrigins{}
	t.Cleanup(func() { origins.Keep(nil) })
	route := udpRoute(service.LocalAddr().String())
	client := netip.MustParseAddrPort("192.0.2.1:1000")
	first, _ := edgeSide(t, origins, "edge-1", route)
	first.Send(client, []byte("hello"))
	b := make([]byte, 100)
	_ = service.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, from, err := service.ReadFrom(b)
	if err != nil {
		t.Fatal(err)
	}
	_ = first.Close()
	_, replies := edgeSide(t, origins, "edge-1", route)
	for deadline := time.Now().Add(5 * time.Second); ; {
		_, _ = service.WriteTo([]byte("push"), from)
		select {
		case r := <-replies:
			if r.client != client || r.payload != "push" {
				t.Fatalf("got %+v", r)
			}
			return
		case <-time.After(50 * time.Millisecond):
			if time.Now().After(deadline) {
				t.Fatal("the push was lost")
			}
		}
	}
}

func TestUDPLocalhostTriesBothLoopbackAddressesAndReportsRefusal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not report refused UDP packets to the sender")
	}
	port := udpService(t, "[::1]:0")
	origins := &UDPOrigins{}
	t.Cleanup(func() { origins.Keep(nil) })
	route := udpRoute("localhost:" + strconv.Itoa(int(port)))
	channel, replies := edgeSide(t, origins, "edge-1", route)
	client := netip.MustParseAddrPort("192.0.2.1:1000")
	for deadline := time.Now().Add(5 * time.Second); ; {
		channel.Send(client, []byte("x"))
		select {
		case <-replies:
			if err := origins.Check(route.ID); !errors.Is(err, ErrUDPOverTCP) { // edgeSide has no datagrams
				t.Fatalf("an answering service is reported as %v", err)
			}
		case <-time.After(50 * time.Millisecond):
			if time.Now().After(deadline) {
				t.Fatal("a service on ::1 was not found")
			}
			continue
		}
		break
	}
	closed, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	route = udpRoute(closed.LocalAddr().String())
	_ = closed.Close()
	channel, _ = edgeSide(t, origins, "edge-2", route)
	for deadline := time.Now().Add(5 * time.Second); !errors.Is(origins.Check(route.ID), ErrOriginUnavailable); time.Sleep(20 * time.Millisecond) {
		channel.Send(client, []byte("x"))
		if time.Now().After(deadline) {
			t.Fatal("a port nobody listens on was not reported")
		}
	}
}

// Too many clients: those that sent a single packet (a forged flood does) go before one that keeps talking.
func TestUDPClientSocketsAreBoundedAndTalkingClientsStay(t *testing.T) {
	if testing.Short() {
		t.Skip("opens thousands of sockets")
	}
	origins := &UDPOrigins{clients: udpClients - 50} // as if other routes held the rest
	route := udpRoute(fmt.Sprintf("127.0.0.1:%d", udpService(t, "127.0.0.1:0")))
	channel, replies := edgeSide(t, origins, "edge-1", route)
	player := netip.MustParseAddrPort("192.0.2.1:1000")
	channel.Send(player, []byte("1"))
	before := seenAs(nextReply(t, replies))
	channel.Send(player, []byte("2"))
	_ = nextReply(t, replies)
	for i := range 200 {
		channel.Send(netip.AddrPortFrom(netip.AddrFrom4([4]byte{198, 51, 100, byte(i)}), 7), []byte("f"))
		_ = nextReply(t, replies)
	}
	channel.Send(player, []byte("3"))
	for {
		if r := nextReply(t, replies); r.client == player {
			if seenAs(r) != before {
				t.Fatal("a talking client lost its socket to a flood")
			}
			break
		}
	}
	if origins.clients > udpClients {
		t.Fatalf("%d sockets", origins.clients)
	}
}

// One viewer using many ports of a machine leaves sockets for the others, and gets its own back when they close.
func TestPrivateUDPViewerCannotTakeEverySocket(t *testing.T) {
	origins := &UDPOrigins{}
	open := func(viewer, key string, clients int) (*udpOrigin, int) {
		origin := origins.origin(hoststate.TunnelConfigRoute{ID: key})
		origin.use(PrivateUDP{Viewer: viewer, Address: netip.MustParseAddrPort("127.0.0.1:9"), Dial: func(netip.AddrPort) (net.Conn, error) {
			conn, other := net.Pipe()
			t.Cleanup(func() { _ = other.Close() })
			return conn, nil
		}})
		t.Cleanup(origin.close)
		origin.mu.Lock()
		defer origin.mu.Unlock()
		for port := range clients {
			origin.open(netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(port+1)))
		}
		return origin, len(origin.clients)
	}
	first, _ := open("one", "a", privateUDPClients)
	open("one", "b", privateUDPClients)
	if _, n := open("one", "c", 1); n != 0 {
		t.Fatal("a viewer passed its limit on another port")
	}
	if _, n := open("two", "d", 10); n != 10 {
		t.Fatalf("another viewer got %d of 10 sockets", n)
	}
	first.close()
	if _, n := open("one", "c", 1); n != 1 {
		t.Fatal("closed sockets still count against the viewer")
	}
}

func TestUDPIdleClientsClose(t *testing.T) {
	origins := &UDPOrigins{}
	route := udpRoute(fmt.Sprintf("127.0.0.1:%d", udpService(t, "127.0.0.1:0")))
	channel, replies := edgeSide(t, origins, "edge-1", route)
	channel.Send(netip.MustParseAddrPort("192.0.2.1:1000"), []byte("x"))
	_ = nextReply(t, replies)
	origin := origins.origin(route)
	origin.expire(time.Now().Add(64 * time.Second))
	if len(origin.clients) != 1 {
		t.Fatal("closed before its idle time")
	}
	origin.expire(time.Now().Add(66 * time.Second))
	if len(origin.clients) != 0 || origins.clients != 0 {
		t.Fatal("an idle client stayed")
	}
}

func TestProxyV2Datagram(t *testing.T) {
	const signature = "0d0a0d0a000d0a515549540a"
	for name, c := range map[string]struct{ client, target, want string }{
		"IPv4": {"192.0.2.1:4660", "127.0.0.1:53", signature + "21" + "12" + "000c" + "c0000201" + "7f000001" + "1234" + "0035"},
		"IPv6": {"[2001:db8::1]:4660", "127.0.0.1:53", signature + "21" + "22" + "0024" + "20010db8000000000000000000000001" + "00000000000000000000ffff7f000001" + "1234" + "0035"},
	} {
		if got := hex.EncodeToString(proxyV2Datagram(netip.MustParseAddrPort(c.client), netip.MustParseAddrPort(c.target))); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, c.want)
		}
	}
}

func TestUDPProxyProtocolGoesOnTheFirstOrEveryPacket(t *testing.T) {
	address := fmt.Sprintf("127.0.0.1:%d", udpService(t, "127.0.0.1:0"))
	client := netip.MustParseAddrPort("192.0.2.1:1000")
	for mode, want := range map[string][2]bool{"": {false, false}, "first": {true, false}, "every": {true, true}} {
		origins := &UDPOrigins{}
		route := udpRoute(address)
		route.ProxyProtocol = mode
		channel, replies := edgeSide(t, origins, "edge-1", route)
		for i, header := range want {
			channel.Send(client, []byte("x"))
			if got := bytes.Contains([]byte(nextReply(t, replies).payload), proxyV2Signature); got != header {
				t.Errorf("mode %q packet %d: header %t", mode, i+1, got)
			}
		}
		origins.Keep(nil)
	}
}
