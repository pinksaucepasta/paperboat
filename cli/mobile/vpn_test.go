package mobile

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/pipe"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
)

// A machine port is dialed before the app's TCP handshake completes, as tailscale's forwardTCP
// (wgengine/netstack/netstack.go:1816-1853): a port the machine does not serve is refused at once with a RST, never
// accepted and then closed with no bytes. Phone test 2026-12-15: a typed bare 100.127.x.y showed
// ERR_SSL_PROTOCOL_ERROR after a long wait instead of falling back to http, as it does over Tailscale.
func TestVPNRefusesUnservedMachinePortsBeforeTheHandshake(t *testing.T) {
	c := testCore(t) // homelab (mch_1) at 100.127.1.7 lists 8000 and 9000
	vpnLink, appLink := pipe.New("", "", vpnMTU)
	v, err := c.newStack(vpnLink, &session{})
	if err != nil {
		t.Fatal(err)
	}
	defer v.close()
	var mu sync.Mutex
	var dialed []int
	v.gateway.dialMachine = func(_ context.Context, _ string, port int) (net.Conn, error) {
		mu.Lock()
		dialed = append(dialed, port)
		mu.Unlock()
		if port != 8000 {
			return nil, errors.New("machine not reachable")
		}
		machine, app := net.Pipe()
		go func() { _, _ = io.WriteString(machine, "served"); _ = machine.Close() }()
		return app, nil
	}
	dials := func() []int { mu.Lock(); defer mu.Unlock(); d := dialed; dialed = nil; return d }

	app := appStack(t, appLink)
	connect := func(port uint16) (*gonet.TCPConn, time.Duration, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		start := time.Now()
		conn, err := gonet.DialContextTCP(ctx, app, tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFrom4([4]byte{100, 127, 1, 7}), Port: port}, ipv4.ProtocolNumber)
		return conn, time.Since(start), err
	}

	// A listed port that answers carries the machine's bytes.
	conn, _, err := connect(8000)
	if err != nil {
		t.Fatalf("listed port 8000: %v", err)
	}
	got, _ := io.ReadAll(conn)
	_ = conn.Close()
	if string(got) != "served" || !slices.Equal(dials(), []int{8000}) {
		t.Fatalf("listed port 8000 read %q; want the machine's bytes", got)
	}
	// A listed port the machine cannot be reached on, and a port it does not list (refused without asking), are
	// refused before the handshake completes.
	for _, port := range []uint16{9000, 4444} {
		conn, took, err := connect(port)
		if err == nil {
			_ = conn.Close()
			t.Fatalf("port %d: connected; want refused", port)
		}
		if !strings.Contains(err.Error(), "refused") || took > 3*time.Second {
			t.Fatalf("port %d: %v after %v; want a prompt refusal", port, err, took)
		}
	}
	if d := dials(); !slices.Equal(d, []int{9000}) {
		t.Fatalf("dialed %v; want only the listed port 9000", d)
	}
	// 443 waits for the hello (a hello naming the machine is the front desk); one naming nothing, as a browser's for a
	// bare address, is reset at once when the machine serves no 443, without asking the server.
	conn, _, err = connect(443)
	if err != nil {
		t.Fatalf("443: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	err = tls.Client(conn, &tls.Config{InsecureSkipVerify: true}).Handshake() //nolint:gosec // only the hello matters
	if err == nil || !strings.Contains(err.Error(), "reset") {
		t.Fatalf("443 hello without a name: %v; want the connection reset", err)
	}
	if d := dials(); len(d) != 0 {
		t.Fatalf("dialed %v for a 443 the machine does not serve", d)
	}
}

// appStack is another app on the device: its own TCP stack at 10.0.0.2 whose packets reach the VPN over link.
func appStack(t *testing.T, link stack.LinkEndpoint) *stack.Stack {
	t.Helper()
	st := stack.New(stack.Options{NetworkProtocols: []stack.NetworkProtocolFactory{ipv4.NewProtocol}, TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol}})
	t.Cleanup(st.Close)
	if err := st.CreateNIC(1, link); err != nil {
		t.Fatal(err)
	}
	address := tcpip.ProtocolAddress{Protocol: ipv4.ProtocolNumber, AddressWithPrefix: tcpip.AddrFrom4([4]byte{10, 0, 0, 2}).WithPrefix()}
	if err := st.AddProtocolAddress(1, address, stack.AddressProperties{}); err != nil {
		t.Fatal(err)
	}
	st.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: 1}})
	return st
}
