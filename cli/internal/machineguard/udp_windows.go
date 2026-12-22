//go:build windows

package machineguard

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"

	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
)

// packetChannel names the packets on a listener's pipe, which carries no other channel.
var packetChannel = udpflow.IDOf("machine guard packets")

// udpSocket is a UDP lease's socket. Its packets reach the daemon as one accepted connection, framed as udpflow frames
// them on a stream, so the accept broker serves it like any protected listener.
type udpSocket struct {
	conn     *net.UDPConn
	accepted atomic.Bool
}

func listenProtectedUDP(ctx context.Context, address, _ string) (net.Listener, error) {
	var lc net.ListenConfig
	conn, err := lc.ListenPacket(ctx, "udp4", address)
	if err != nil {
		return nil, windowsProtectedListenError(err)
	}
	return &udpSocket{conn: conn.(*net.UDPConn)}, nil
}

func (s *udpSocket) Accept() (net.Conn, error) {
	if s.accepted.Swap(true) {
		return nil, net.ErrClosed // the daemon takes the socket once, and binds it again after a lost pipe
	}
	near, far := net.Pipe()
	go func() {
		defer safego.Report()
		defer s.conn.Close()
		channel, err := udpflow.Accept(near, nil, packetChannel, func(client netip.AddrPort, payload []byte) {
			_, _ = s.conn.WriteToUDPAddrPort(payload, client)
		}, nil)
		if err != nil {
			return
		}
		go func() { <-channel.Done(); s.conn.Close() }()
		defer channel.Close()
		_ = servePackets(s.conn, channel.Send)
	}()
	return far, nil
}

func (s *udpSocket) Close() error   { return s.conn.Close() }
func (s *udpSocket) Addr() net.Addr { return s.conn.LocalAddr() }

// AcquireMachineUDP is AcquireMachine for a UDP port.
func (c *Client) AcquireMachineUDP(ctx context.Context, account, machine, hostname string, preferred netip.Addr, port int) (PacketListener, netip.Addr, error) {
	in := request{Operation: "acquire", Hostname: hostname, IP: preferred.String(), Port: port, Protocol: protocolField(true)}
	if c.claims.Load() {
		in.Account, in.Machine = account, machine
	}
	listener, ip, err := c.acquire(ctx, in)
	if err != nil {
		return nil, netip.Addr{}, err
	}
	return &ownedPackets{listener: listener}, ip, nil
}

type ownedPackets struct {
	listener net.Listener
	mu       sync.Mutex
	channel  *udpflow.Channel
	closed   bool
}

func (p *ownedPackets) Serve(handler func(netip.AddrPort, []byte)) error {
	conn, err := p.listener.Accept()
	if err != nil {
		return err
	}
	channel, err := udpflow.Open(conn, nil, packetChannel, handler, nil)
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.channel = channel
	closed := p.closed
	p.mu.Unlock()
	if closed {
		_ = channel.Close()
	}
	<-channel.Done()
	return net.ErrClosed
}

func (p *ownedPackets) Send(client netip.AddrPort, payload []byte) {
	p.mu.Lock()
	channel := p.channel
	p.mu.Unlock()
	if channel != nil {
		channel.Send(client, payload)
	}
}

func (p *ownedPackets) Close() error {
	p.mu.Lock()
	p.closed = true
	channel := p.channel
	p.mu.Unlock()
	err := p.listener.Close() // withdraws the lease, which ends the guard's socket and its pipe
	if channel != nil {
		err = errors.Join(err, channel.Close())
	}
	return err
}
