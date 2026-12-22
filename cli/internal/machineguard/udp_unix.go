//go:build linux || darwin

package machineguard

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

func (l *guardedLease) protocol() string {
	if l.udp {
		return "udp"
	}
	return "tcp"
}

// udpSocket is a UDP lease's socket, held and handed over like a listening one.
type udpSocket struct{ *net.UDPConn }

func (*udpSocket) Accept() (net.Conn, error) { return nil, errors.ErrUnsupported }
func (s *udpSocket) Addr() net.Addr          { return s.LocalAddr() }

// AcquireMachineUDP is AcquireMachine for a UDP port.
func (c *Client) AcquireMachineUDP(ctx context.Context, account, machine, hostname string, preferred netip.Addr, port int) (PacketListener, netip.Addr, error) {
	in := request{Operation: "acquire", Hostname: hostname, IP: preferred.String(), Port: port, Protocol: protocolField(true)}
	if c.claims.Load() {
		in.Account, in.Machine = account, machine
	}
	file, ip, _, err := c.acquireFile(ctx, in)
	if err != nil {
		return nil, netip.Addr{}, err
	}
	defer file.Close()
	conn, err := net.FilePacketConn(file)
	udp, ok := conn.(*net.UDPConn)
	if err == nil && !ok {
		err = errors.Join(errors.New("machine guard returned no UDP socket"), conn.Close())
	}
	if err != nil {
		return nil, netip.Addr{}, errors.Join(err, c.release(ip, port, true))
	}
	packets := &ownedPackets{conn: udp, release: func() error { return c.release(ip, port, true) }}
	if usermode.Enabled() { // no firewall rule keeps others out; this daemon is the guard's own user
		packets.allow = (&packetCallers{to: udp.LocalAddr(), sockets: udpSocketsOn, held: socketHeldHere}).allow
	}
	return packets, ip, nil
}

type ownedPackets struct {
	conn    *net.UDPConn
	allow   func(netip.AddrPort) bool // nil: the firewall rules decide
	release func() error
	once    sync.Once
	err     error
}

func (p *ownedPackets) Serve(handler func(netip.AddrPort, []byte)) error {
	if p.allow == nil {
		return servePackets(p.conn, handler)
	}
	return servePackets(p.conn, func(client netip.AddrPort, payload []byte) {
		if p.allow(client) {
			handler(client, payload)
		}
	})
}

func (p *ownedPackets) Send(client netip.AddrPort, payload []byte) {
	_, _ = p.conn.WriteToUDPAddrPort(payload, client) // a full buffer or a client that is gone loses the packet
}

func (p *ownedPackets) Close() error {
	p.once.Do(func() { p.err = errors.Join(p.release(), p.conn.Close()) })
	return p.err
}

// release withdraws one listener of this connection.
func (c *Client) release(ip netip.Addr, port int, udp bool) error {
	_, file, err := c.exchange(context.Background(), request{Operation: "release", IP: ip.String(), Port: port, Protocol: protocolField(udp)})
	if file != nil {
		err = errors.Join(err, file.Close())
	}
	return err
}

// acquireFile exchanges one acquire for the listener's descriptor and the address the guard assigned. handoff: the
// descriptor is a socket pair of checked connections.
func (c *Client) acquireFile(ctx context.Context, in request) (file *os.File, ip netip.Addr, handoff bool, err error) {
	out, file, err := c.exchange(ctx, in)
	if err != nil {
		return nil, netip.Addr{}, false, err
	}
	ip = netip.MustParseAddr(in.IP)
	if out.IP != "" {
		assigned, parseErr := netip.ParseAddr(out.IP)
		if parseErr != nil {
			if file != nil {
				file.Close()
			}
			return nil, netip.Addr{}, false, errors.New("machine guard returned an invalid address")
		}
		ip = assigned
	}
	if file == nil {
		return nil, netip.Addr{}, false, errors.New("machine guard returned no listener")
	}
	return file, ip, out.Handoff, nil
}
