package mobile

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"syscall"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/fdbased"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"
)

// The VPN gives other apps on the phone the laptop's private access: each machine at 100.127.x.y (its 127.100.x.y slot)
// and machine names answered by the phone's DNS at 100.127.0.1. Kotlin's VpnService owns the TUN (routes only
// 100.127.0.0/16, excludes this app so the core's own sockets never loop) and hands its fd here, as tailscale-android
// does (~/ref/tailscale-android/libtailscale/net.go:186-216). Flows end in a userspace gVisor stack; every TCP flow is
// carried to the same port on the machine by the laptop's per-connection path (NativePrivateTCPAccess.DialMachine,
// cli/internal/hostruntime/preview/native_private_tcp.go:187, bridged like daemoncmd/coordinator_forward.go:114-191).
// UDP to machines is not carried: private access is TCP-only (cli/internal/nativeprivate/binding.go:67).

const (
	vpnMTU          = 1280
	vpnNIC          = tcpip.NICID(1)
	maxVPNFlows     = 512
	flowDialTimeout = 30 * time.Second
)

type vpnStack struct {
	fd      int // the TUN; Android keeps the VPN up until it is closed
	stack   *stack.Stack
	flows   chan struct{} // bounds concurrent flows
	ctx     context.Context
	cancel  context.CancelFunc
	gateway *gateway
	dns     *resolverDNS
	wg      sync.WaitGroup
}

func (c *Core) vpnState() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.vpn != nil {
		return map[string]any{"state": "on", "address": vpnGateway.String()}
	}
	return map[string]any{"state": "off"}
}

// StartVPN serves the established TUN fd. The fd is owned by Go from here and closed by StopVPN.
func (c *Core) StartVPN(fd int) error {
	s, err := c.currentSession()
	if err != nil {
		_ = syscall.Close(fd)
		return encodeError(err)
	}
	if _, _, err := c.refreshInventory(c.lifetime); err != nil && c.inventory.localDomain() == "" {
		// Addresses still work from the last list; only refuse when there was never one.
		var u *userError
		if errors.As(err, &u) && u.code == "signed_out" {
			_ = syscall.Close(fd)
			return encodeError(err)
		}
	}
	c.StopVPN()
	v, err := c.newVPNStack(fd, s)
	if err != nil {
		return encodeError(failure("vpn", "Paperboat could not start the VPN on this phone. Turn it off and on again.", err))
	}
	c.mu.Lock()
	c.vpn = v
	c.mu.Unlock()
	c.emit("vpn", c.vpnState())
	return nil
}

// StopVPN stops the stack and closes the TUN fd; Kotlin then tears the VpnService down.
func (c *Core) StopVPN() {
	c.mu.Lock()
	v := c.vpn
	c.vpn = nil
	c.mu.Unlock()
	if v == nil {
		return
	}
	v.cancel()
	v.gateway.close()
	v.stack.Close()
	v.stack.Wait() // the fd's readers have stopped before it is closed (fdbased does not own it)
	v.wg.Wait()
	_ = syscall.Close(v.fd)
	c.emit("vpn", c.vpnState())
}

// NetworkChanged gives the underlying network's DNS servers (comma separated) for names outside the local domain, and
// reconnects terminals at once instead of waiting for their old path to time out (AND net.go:248-263 does the same
// for netmon).
func (c *Core) NetworkChanged(dnsServers string) {
	var servers []string
	for _, field := range strings.Split(dnsServers, ",") {
		if addr, err := netip.ParseAddr(strings.TrimSpace(field)); err == nil && !vpnPrefix.Contains(addr) {
			servers = append(servers, netip.AddrPortFrom(addr, 53).String())
		}
	}
	c.mu.Lock()
	c.dns = servers
	c.mu.Unlock()
	c.TerminalReconnectAll()
}

func (c *Core) upstreamDNS() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.dns...)
}

func (c *Core) newVPNStack(fd int, s *session) (*vpnStack, error) {
	st := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol, ipv6.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})
	endpoint, err := fdbased.New(&fdbased.Options{FDs: []int{fd}, MTU: vpnMTU, RXChecksumOffload: true})
	if err != nil {
		st.Close()
		_ = syscall.Close(fd)
		return nil, err
	}
	if err := st.CreateNIC(vpnNIC, endpoint); err != nil {
		st.Close()
		_ = syscall.Close(fd)
		return nil, errors.New(err.String())
	}
	// Promiscuous + spoofing: the stack accepts packets for every 100.127.x.y and answers as that address.
	if err := st.SetPromiscuousMode(vpnNIC, true); err != nil {
		st.Close()
		_ = syscall.Close(fd)
		return nil, errors.New(err.String())
	}
	if err := st.SetSpoofing(vpnNIC, true); err != nil {
		st.Close()
		_ = syscall.Close(fd)
		return nil, errors.New(err.String())
	}
	st.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: vpnNIC}, {Destination: header.IPv6EmptySubnet, NIC: vpnNIC}})

	ctx, cancel := context.WithCancel(c.lifetime)
	v := &vpnStack{fd: fd, stack: st, flows: make(chan struct{}, maxVPNFlows), ctx: ctx, cancel: cancel}
	v.dns = &resolverDNS{core: c}
	v.gateway = newGateway(c, s)
	tcpForwarder := tcp.NewForwarder(st, 0, maxVPNFlows, func(r *tcp.ForwarderRequest) { v.acceptTCP(c, s, r) })
	st.SetTransportProtocolHandler(tcp.ProtocolNumber, tcpForwarder.HandlePacket)
	udpForwarder := udp.NewForwarder(st, func(r *udp.ForwarderRequest) bool { return v.acceptUDP(r) })
	st.SetTransportProtocolHandler(udp.ProtocolNumber, udpForwarder.HandlePacket)
	return v, nil
}

func (v *vpnStack) acquire() bool {
	select {
	case v.flows <- struct{}{}:
		return true
	default:
		return false
	}
}

func (v *vpnStack) release() { <-v.flows }

func (v *vpnStack) acceptTCP(c *Core, s *session, r *tcp.ForwarderRequest) {
	id := r.ID()
	if id.LocalAddress.Len() != 4 || !v.acquire() {
		r.Complete(true)
		return
	}
	dst := netip.AddrFrom4(id.LocalAddress.As4())
	port := int(id.LocalPort)
	var machineID string
	switch {
	case dst == vpnGateway && (port == 80 || port == 443 || port == 53):
	case vpnPrefix.Contains(dst):
		m, ok := c.inventory.machineAt(dst)
		if !ok || !m.Online {
			v.release()
			r.Complete(true) // unknown or offline machine: refuse at once so the app shows "connection refused"
			return
		}
		machineID = m.ID
	default:
		v.release()
		r.Complete(true)
		return
	}
	var wq waiter.Queue
	ep, err := r.CreateEndpoint(&wq)
	if err != nil {
		v.release()
		r.Complete(true)
		return
	}
	r.Complete(false)
	ep.SocketOptions().SetKeepAlive(true)
	conn := gonet.NewTCPConn(&wq, ep)
	v.wg.Add(1)
	go func() {
		defer v.wg.Done()
		defer v.release()
		switch {
		case dst == vpnGateway && port == 53:
			v.dns.serveTCP(v.ctx, conn)
		case dst == vpnGateway:
			v.gateway.serve(conn, port == 443)
		case port == 443:
			// https://<alias>.<domain> on the machine's address is the laptop's front desk name: terminate it with
			// the local CA when the hello names it, otherwise carry the bytes to the machine's own 443.
			v.gateway.serveMachineTLS(v.ctx, conn, machineID)
		default:
			bridgeToMachine(v.ctx, s, conn, machineID, port)
		}
	}()
}

// bridgeToMachine carries one app connection to the machine's port (coordinator_forward.go:143-170).
func bridgeToMachine(ctx context.Context, s *session, local net.Conn, machineID string, port int) {
	defer local.Close()
	dialCtx, cancel := context.WithTimeout(ctx, flowDialTimeout)
	remote, err := s.private.DialMachine(dialCtx, machineID, port)
	cancel()
	if err != nil {
		return
	}
	defer remote.Close()
	bridge(ctx, local, remote)
}

func bridge(ctx context.Context, a, b net.Conn) {
	done := make(chan struct{}, 2)
	copyHalf := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if half, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = half.CloseWrite()
		} else {
			_ = dst.Close()
		}
		done <- struct{}{}
	}
	go copyHalf(a, b)
	go copyHalf(b, a)
	select {
	case <-done:
		<-done
	case <-ctx.Done():
		_ = a.Close()
		_ = b.Close()
	}
}

func (v *vpnStack) acceptUDP(r *udp.ForwarderRequest) bool {
	id := r.ID()
	if id.LocalAddress.Len() != 4 || netip.AddrFrom4(id.LocalAddress.As4()) != vpnGateway || id.LocalPort != 53 {
		return false // only DNS is answered over UDP
	}
	if !v.acquire() {
		return true
	}
	var wq waiter.Queue
	ep, err := r.CreateEndpoint(&wq)
	if err != nil {
		v.release()
		return true
	}
	conn := gonet.NewUDPConn(&wq, ep)
	v.wg.Add(1)
	go func() {
		defer v.wg.Done()
		defer v.release()
		v.dns.serveUDP(v.ctx, conn)
	}()
	return true
}
