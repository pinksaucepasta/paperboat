//go:build linux

package mobile

import (
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/networkmonitor"
	"github.com/pinksaucepasta/paperboat/cli/internal/privatedomain"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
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

// The VPN gives other apps on the device the laptop's private access: each machine at 100.127.x.y (its 127.100.x.y slot)
// and machine names answered by the device's DNS at 100.127.0.1. Kotlin's VpnService owns the TUN (routes only
// 100.127.0.0/16, excludes this app so the core's own sockets never loop) and hands its fd here, as tailscale-android
// does (~/ref/tailscale-android/libtailscale/net.go:186-216). Flows end in a userspace gVisor stack; every TCP flow is
// carried to the same port on the machine by the laptop's per-connection path (NativePrivateTCPAccess.DialMachine,
// cli/internal/hostruntime/tunnellease/native_private_tcp.go:187, bridged like daemoncmd/coordinator_forward.go:114-191).
// UDP is carried per target instead (udp.go).

const (
	vpnMTU          = 1280
	vpnNIC          = tcpip.NICID(1)
	maxVPNFlows     = 512
	maxGatewayFlows = 128
	maxDNSFlows     = 64 // DNS has its own pool: a burst of lookups never starves machine connections
	maxMachineFlows = 16 // per machine, so one app's port scan cannot hold every slot or flood grant requests
	flowDialTimeout = 30 * time.Second
	refusalMemory   = 10 * time.Second // a refused machine port answers at once for this long
	listingRefresh  = 2 * time.Second  // a port missing from the listing reads it again at most this often
	listingWait     = 5 * time.Second
	flowIdle        = 10 * time.Minute
	halfCloseWait   = time.Minute
)

type vpnStack struct {
	fd           int                                // the TUN; Android keeps the VPN up until it is closed
	link         func() (stack.LinkEndpoint, error) // a new endpoint on the same TUN, for a rebuild (restartVPN)
	stack        *stack.Stack
	flows        chan struct{} // bounds concurrent flows to machines
	gatewayFlows chan struct{} // bounds concurrent TCP flows to 100.127.0.1
	exitFlows    chan struct{} // bounds concurrent flows through the exit node (exit.go)
	exitNames    *exitNames
	dnsSlots     chan struct{}
	guard        *flowGuard
	listing      *portListing
	udp          udpLinks
	ctx          context.Context
	cancel       context.CancelFunc
	gateway      *gateway
	dns          *resolverDNS
	wg           sync.WaitGroup
}

func (c *Core) vpnState() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := map[string]any{"state": "off"}
	if exit := c.exitSelected(); exit != nil {
		state["exit"] = exit
	}
	if c.vpn != nil {
		state["state"], state["address"] = "on", vpnGateway.String()
	}
	// Named with the VPN off too: Android sends the app's own lookups to a Private DNS host as well, so the app is
	// slow or fails there, and the person is told wherever they are.
	if c.privateDNS != "" {
		state["privateDns"] = c.privateDNS
	}
	return state
}

// StartVPN serves the established TUN fd. The fd is owned by Go from here and closed by StopVPN.
func (c *Core) StartVPN(fd int) error {
	s, err := c.currentSession()
	if err != nil {
		_ = syscall.Close(fd)
		return c.encode("vpn", err)
	}
	if _, _, err := c.refreshInventory(c.lifetime); err != nil && c.inventory.localDomain() == "" {
		// Addresses still work from the last list; only refuse when there was never one.
		var u *userError
		if errors.As(err, &u) && u.code == "signed_out" {
			_ = syscall.Close(fd)
			return c.encode("vpn", err)
		}
	}
	c.StopVPN()
	v, err := c.newVPNStack(fd, s)
	if err != nil {
		return c.encode("vpn", failure("vpn", "Paperboat could not start the VPN on this phone. Turn it off and on again.", err))
	}
	c.mu.Lock()
	if c.session != s { // signed out while the VPN was starting
		c.mu.Unlock()
		v.close()
		return encodeError(failure("signed_out", "This phone signed out while the VPN was starting.", nil))
	}
	c.vpn = v
	c.mu.Unlock()
	c.succeeded("vpn")
	c.emit("vpn", c.vpnState())
	c.presenceChanged()
	return nil
}

// StopVPN stops the stack and closes the TUN fd; Kotlin then tears the VpnService down.
func (c *Core) StopVPN() {
	c.vpnMu.Lock()
	defer c.vpnMu.Unlock()
	c.mu.Lock()
	v := c.vpn
	c.vpn = nil
	c.mu.Unlock()
	if v == nil {
		return
	}
	v.close()
	c.emit("vpn", c.vpnState())
	c.presenceChanged()
}

// restartVPN rebuilds the running VPN's stack on the same TUN for a newly selected workspace: every flow (reset), the
// gateway's connections, the per-machine guard and the port listing end with the old workspace, while Android's VPN
// stays up. Packets that arrive meanwhile wait in the TUN. If the rebuild fails the VPN is stopped, which Kotlin and the
// UI see as an ordinary vpn event.
func (c *Core) restartVPN(s *session) {
	c.vpnMu.Lock()
	defer c.vpnMu.Unlock()
	c.mu.Lock()
	v := c.vpn
	c.mu.Unlock()
	if v == nil {
		return
	}
	v.stop()
	next, err := c.stackOn(v.link, s)
	c.mu.Lock()
	if err == nil && c.vpn == v {
		next.fd = v.fd
		c.vpn = next
		c.mu.Unlock()
		return
	}
	ours := c.vpn == v
	if ours {
		c.vpn = nil
	}
	c.mu.Unlock()
	if next != nil {
		next.stop()
	}
	if ours {
		_ = syscall.Close(v.fd)
		c.report("vpn", err)
		c.emit("vpn", c.vpnState())
		c.presenceChanged()
	}
}

func (v *vpnStack) close() {
	v.stop()
	_ = syscall.Close(v.fd)
}

// stop ends everything but the TUN fd.
func (v *vpnStack) stop() {
	v.cancel()
	v.gateway.close()
	v.stack.Close()
	v.stack.Wait() // the fd's readers have stopped before it is closed or reused (fdbased does not own it)
	v.wg.Wait()
}

// NetworkChanged gives the underlying network's DNS servers (comma separated) for names outside the local domain, its
// Private DNS hostname ("" when off or automatic), its interface name and its handle (0 when there is no network).
// The peer engines are told every time, so their sockets and paths (direct and relay) follow the device instead of
// staying bound to the old network until the app restarts. When the default network itself moved, the terminals
// reconnect once the engines have read the new state, instead of waiting for their old path to time out; a change
// of DNS or capabilities alone leaves live streams alone. Tailscale-android does the same
// (libtailscale/net.go:248-263, backend.go:301-313).
func (c *Core) NetworkChanged(dnsServers, privateDNS, defaultInterface string, network int64) {
	var servers []string
	for _, field := range strings.Split(dnsServers, ",") {
		if addr, err := netip.ParseAddr(strings.TrimSpace(field)); err == nil && !vpnPrefix.Contains(addr) {
			servers = append(servers, netip.AddrPortFrom(addr, 53).String())
		}
	}
	privateDNS = strings.ToLower(strings.TrimSpace(privateDNS))
	if len(privateDNS) > 253 || strings.ContainsAny(privateDNS, " \t\r\n") {
		privateDNS = "private DNS" // never show the user a malformed name; the warning still stands
	}
	c.mu.Lock()
	vpn := c.vpn != nil
	changed := c.privateDNS != privateDNS
	c.privateDNS = privateDNS
	moved := network != c.network || defaultInterface != c.networkInterface
	replaced := network != 0 && c.lastNetwork != 0 && network != c.lastNetwork
	c.network, c.networkInterface = network, defaultInterface
	if network != 0 {
		c.lastNetwork = network
	}
	askAgain := replaced || !slices.Equal(c.dns, servers) // two networks can both have their DNS at 192.168.1.1
	c.dns = servers
	if askAgain { // another network can have a host of its own by a machine's name
		c.names = new(sshnames.Checker)
		maps.DeleteFunc(c.proofs, func(_ string, p *privatedomain.Proof) bool { return p.State() == privatedomain.Blocked }) // this network may let the check through
	}
	s, names := c.session, c.names
	c.mu.Unlock()
	if changed {
		c.emit("vpn", c.vpnState())
	}
	networkmonitor.SetDefaultInterface(defaultInterface)
	if moved {
		// Kept-alive connections to the server are on the old network: the next call (a reattach's resolve) would
		// wait out its timeout on one. NetBird drops them on a network change too (client/netevents, sweep).
		c.http.CloseIdleConnections()
	}
	go func() {
		if s != nil {
			s.tunnel.LinkChanged(replaced) // returns once the engines have read the new state (at most ~2 s)
		}
		if moved {
			c.TerminalReconnectAll()
		}
		if askAgain && vpn {
			_, _, _ = c.refreshInventory(c.lifetime) // the names the VPN answers
		}
		c.mu.Lock()
		latest := names == c.names // else the change after this one does it
		c.mu.Unlock()
		if askAgain && latest {
			c.inventory.keepNamesOf(names)
		}
	}()
}

func (c *Core) upstreamDNS() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.dns...)
}

func (c *Core) newVPNStack(fd int, s *session) (*vpnStack, error) {
	v, err := c.stackOn(func() (stack.LinkEndpoint, error) {
		return fdbased.New(&fdbased.Options{FDs: []int{fd}, MTU: vpnMTU, RXChecksumOffload: true})
	}, s)
	if err != nil {
		_ = syscall.Close(fd)
		return nil, err
	}
	v.fd = fd
	return v, nil
}

// stackOn serves a new endpoint from link, and keeps link for a rebuild.
func (c *Core) stackOn(link func() (stack.LinkEndpoint, error), s *session) (*vpnStack, error) {
	endpoint, err := link()
	if err != nil {
		return nil, err
	}
	v, err := c.newStack(endpoint, s)
	if err != nil {
		return nil, err
	}
	v.link = link
	return v, nil
}

// newStack serves the flows arriving on endpoint: the TUN, or a test's pipe.
func (c *Core) newStack(endpoint stack.LinkEndpoint, s *session) (*vpnStack, error) {
	st := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol, ipv6.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})
	if err := st.CreateNIC(vpnNIC, endpoint); err != nil {
		st.Close()
		return nil, errors.New(err.String())
	}
	// Promiscuous + spoofing: the stack accepts packets for every 100.127.x.y and answers as that address.
	if err := st.SetPromiscuousMode(vpnNIC, true); err != nil {
		st.Close()
		return nil, errors.New(err.String())
	}
	if err := st.SetSpoofing(vpnNIC, true); err != nil {
		st.Close()
		return nil, errors.New(err.String())
	}
	st.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: vpnNIC}, {Destination: header.IPv6EmptySubnet, NIC: vpnNIC}})

	ctx, cancel := context.WithCancel(c.lifetime)
	v := &vpnStack{fd: -1, stack: st, flows: make(chan struct{}, maxVPNFlows), gatewayFlows: make(chan struct{}, maxGatewayFlows), dnsSlots: make(chan struct{}, maxDNSFlows), exitFlows: make(chan struct{}, maxExitFlows), exitNames: &exitNames{}, guard: newFlowGuard(), ctx: ctx, cancel: cancel}
	v.listing = &portListing{core: c, refresh: func(ctx context.Context) error {
		_, _, servicesErr, err := c.loadInventory(ctx)
		return errors.Join(err, servicesErr)
	}}
	v.gateway = newGateway(c, s, v.guard)
	v.dns = &resolverDNS{core: c, exitTakes: v.gateway.exitTakes, exitNames: v.exitNames}
	tcpForwarder := tcp.NewForwarder(st, 0, maxVPNFlows, func(r *tcp.ForwarderRequest) { v.acceptTCP(c, r) })
	st.SetTransportProtocolHandler(tcp.ProtocolNumber, tcpForwarder.HandlePacket)
	udpForwarder := udp.NewForwarder(st, func(r *udp.ForwarderRequest) bool { return v.acceptUDP(c, r) })
	st.SetTransportProtocolHandler(udp.ProtocolNumber, udpForwarder.HandlePacket)
	return v, nil
}

// pool is the flow budget a destination draws from: the gateway's own (DNS over TCP, http, https at 100.127.0.1)
// apart from the machines', so an app holding gateway connections cannot starve machine flows, or the reverse.
func (v *vpnStack) pool(dst netip.Addr) chan struct{} {
	if dst == vpnGateway {
		return v.gatewayFlows
	}
	return v.flows
}

func acquire(pool chan struct{}) bool {
	select {
	case pool <- struct{}{}:
		return true
	default:
		return false
	}
}

func (v *vpnStack) acceptTCP(c *Core, r *tcp.ForwarderRequest) {
	id := r.ID()
	dst, _ := netip.AddrFromSlice(id.LocalAddress.AsSlice())
	if !vpnPrefix.Contains(dst) {
		v.acceptExit(r, dst, id.LocalPort)
		return
	}
	pool := v.pool(dst)
	if !acquire(pool) {
		r.Complete(true)
		return
	}
	release := func() { <-pool }
	port := int(id.LocalPort)
	// What the address stands for: a machine, or a published LAN host (service). target is its ID, for its grants and
	// its share of the flows.
	var target string
	host, service := c.inventory.lanAt(dst)
	dialTarget := v.gateway.dialMachine
	switch {
	case dst == vpnGateway && (port == 80 || port == 443 || port == 53):
	case vpnPrefix.Contains(dst):
		online := host.online
		if target = host.id; service {
			dialTarget = v.gateway.dialService
		} else {
			m, ok := c.inventory.machineAt(dst)
			target, online = m.ID, ok && m.Online
		}
		if !online {
			release()
			r.Complete(true) // unknown or offline machine: refuse at once so the app shows "connection refused"
			return
		}
		// 443's remembered refusal is checked after the hello: the front desk on that port never asks the server.
		if port != 443 && v.guard.refused(target, port) || !v.guard.admit(target) {
			release()
			r.Complete(true)
			return
		}
	default:
		release()
		r.Complete(true)
		return
	}
	v.wg.Add(1) // the dial below runs before the flow's own goroutine exists
	defer v.wg.Done()
	refuse := func() {
		release()
		if target != "" {
			v.guard.done(target)
		}
		r.Complete(true)
	}
	// As tailscale's forwardTCP (wgengine/netstack/netstack.go:1816-1853): a machine port is dialed before the app's
	// handshake completes, and a port the machine does not serve is refused with a RST. Accepting first and closing
	// with no bytes showed a typed bare address as ERR_SSL_PROTOCOL_ERROR instead of falling back to http.
	// 443 cannot be decided before the hello: a hello naming the machine is the front desk, answered here.
	// http to a machine with nothing on 80 shows the machine's page, as https://<name> does, so a typed bare address
	// opens the machine as its name does (phone test 2026-12-16: only 8765 served, the address opened nothing).
	var remote net.Conn
	// A LAN host is dialed on any port; only http to one that is known to serve the web elsewhere opens that port, as
	// its name does on a laptop.
	page := false
	serves := func() bool { return service || v.listing.serves(v.ctx, target, port) }
	if target != "" && port != 443 {
		var err error
		switch {
		case service && port == 80 && host.web && host.name != "" && wire.DefaultWebPort(host.ports) != 80, !service && port == 80 && !serves() && c.inventory.pageHost(dst) != "":
			page = true
		case serves():
			if remote, err = v.guard.dial(v.ctx, dialTarget, target, port); err != nil {
				refuse()
				return
			}
		default:
			refuse()
			return
		}
	}
	var wq waiter.Queue
	ep, err := r.CreateEndpoint(&wq)
	if err != nil {
		if remote != nil {
			_ = remote.Close()
		}
		refuse()
		return
	}
	r.Complete(false)
	ep.SocketOptions().SetKeepAlive(true)
	// The flow's slots go back when its connection closes, also after it is handed to the gateway's http server, so
	// idle connections there stay within the pools.
	conn := &heldConn{TCPConn: gonet.NewTCPConn(&wq, ep), free: func() {
		release()
		if target != "" {
			v.guard.done(target)
		}
	}}
	v.wg.Add(1)
	go func() {
		defer v.wg.Done()
		switch {
		case dst == vpnGateway && port == 53:
			defer conn.Close()
			v.dns.serveTCP(v.ctx, conn)
		case dst == vpnGateway || page:
			v.gateway.serve(conn, dst == vpnGateway && port == 443)
		case port == 443:
			reset := func() {
				ep.SocketOptions().SetLinger(tcpip.LingerOption{Enabled: true}) // a zero linger closes with a RST
				_ = conn.Close()
			}
			ours := func(name string) bool {
				if service {
					return host.web && name != "" && c.inventory.canonical(name) == host.name
				}
				return v.gateway.isMachineName(target, name)
			}
			v.gateway.serveNamedTLS(v.ctx, conn, ours, func() bool { return !v.guard.refused(target, 443) && serves() },
				func() (net.Conn, error) { return v.guard.dial(v.ctx, dialTarget, target, 443) }, reset)
		default:
			defer conn.Close()
			defer remote.Close()
			bridge(v.ctx, conn, remote)
		}
	}()
}

// heldConn is a flow's connection that hands back its slots once, when it is closed.
type heldConn struct {
	*gonet.TCPConn
	once sync.Once
	free func()
}

func (c *heldConn) Close() error {
	err := c.TCPConn.Close()
	c.once.Do(c.free)
	return err
}

// portListing says whether a machine may answer on a port: its live listing names the port, or there is no live
// listing to go by (the server decides when the port is dialed). A miss reads the listing again, so a service started
// since is not refused: a miss waits for the refresh in flight rather than starting its own, refreshes start at most
// every listingRefresh (a port scan cannot flood the server), and while the last one failed the server decides.
type portListing struct {
	core    *Core
	refresh func(context.Context) error
	mu      sync.Mutex // held while a refresh runs
	at      time.Time  // when the last refresh finished
	failed  bool
}

func (l *portListing) serves(ctx context.Context, machineID string, port int) bool {
	return l.await(ctx, func() bool { listed, known := l.core.inventory.announces(machineID, port); return listed || !known })
}

func (l *portListing) await(ctx context.Context, listed func() bool) bool {
	if listed() {
		return true
	}
	missed := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.at.Before(missed) || time.Since(l.at) < listingRefresh {
		return l.failed || listed()
	}
	refreshCtx, cancel := context.WithTimeout(ctx, listingWait)
	err := l.refresh(refreshCtx)
	cancel()
	l.at = time.Now() // a miss during this refresh takes its result
	if l.failed = err != nil; l.failed {
		if ctx.Err() == nil { // the VPN stopping is no failure
			l.core.report("vpn_listing", err) // once per streak
		}
		return true
	}
	l.core.succeeded("vpn_listing")
	return listed()
}

// flowGuard bounds what apps on the device can make the core do per machine: at most maxMachineFlows connections at
// once, and a port the server just refused is refused locally for refusalMemory instead of asking for a grant again.
type flowGuard struct {
	mu       sync.Mutex
	active   map[string]int
	refusals map[string]time.Time
}

func newFlowGuard() *flowGuard {
	return &flowGuard{active: map[string]int{}, refusals: map[string]time.Time{}}
}

func refusalKey(machineID string, port int) string { return machineID + ":" + strconv.Itoa(port) }

// refused says whether the server refused the machine's port within refusalMemory.
func (g *flowGuard) refused(machineID string, port int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if until, ok := g.refusals[refusalKey(machineID, port)]; ok {
		if time.Now().Before(until) {
			return true
		}
		delete(g.refusals, refusalKey(machineID, port))
	}
	return false
}

// admit takes a machine slot; the caller hands it back with done.
func (g *flowGuard) admit(machineID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.active[machineID] >= maxMachineFlows {
		return false
	}
	g.active[machineID]++
	return true
}

func (g *flowGuard) done(machineID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.active[machineID]--; g.active[machineID] <= 0 {
		delete(g.active, machineID)
	}
}

func (g *flowGuard) refuse(machineID string, port int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.refusals) > 4096 {
		clear(g.refusals)
	}
	g.refusals[refusalKey(machineID, port)] = time.Now().Add(refusalMemory)
}

// dial asks for a connection to the machine's port (coordinator_forward.go:143-170). A refusal by the server is
// remembered, so an app's retries (or a port scan) are refused locally instead of asking for a grant each time.
func (g *flowGuard) dial(ctx context.Context, dial func(context.Context, string, int) (net.Conn, error), machineID string, port int) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, flowDialTimeout)
	defer cancel()
	remote, err := dial(ctx, machineID, port)
	var refused *api.APIError
	if errors.Is(err, tunnellease.ErrPrivateTCPAccessForbidden) || errors.Is(err, lanroute.ErrNoAccess) || errors.Is(err, lanroute.ErrNotPublished) || errors.As(err, &refused) && refused.Code == "service_not_announced" {
		g.refuse(machineID, port)
	}
	return remote, err
}

// bridge copies both ways until both halves end, the flow sits idle for flowIdle, or one half has ended and the other
// does not follow within halfCloseWait.
func bridge(ctx context.Context, a, b net.Conn) {
	var last atomic.Int64
	last.Store(time.Now().UnixNano())
	done := make(chan struct{}, 2)
	copyHalf := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, activityReader{src, &last})
		if half, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = half.CloseWrite()
		} else {
			_ = dst.Close()
		}
		done <- struct{}{}
	}
	go copyHalf(a, b)
	go copyHalf(b, a)
	closeBoth := func() { _ = a.Close(); _ = b.Close() }
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	var halfDeadline <-chan time.Time
	for finished := 0; finished < 2; {
		select {
		case <-done:
			finished++
			if finished == 1 {
				halfDeadline = time.After(halfCloseWait)
			}
		case <-halfDeadline:
			closeBoth()
		case <-ticker.C:
			if time.Since(time.Unix(0, last.Load())) > flowIdle {
				closeBoth()
			}
		case <-ctx.Done():
			closeBoth()
		}
	}
}

type activityReader struct {
	r    io.Reader
	last *atomic.Int64
}

func (a activityReader) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if n > 0 {
		a.last.Store(time.Now().UnixNano())
	}
	return n, err
}

func (v *vpnStack) acceptUDP(c *Core, r *udp.ForwarderRequest) bool {
	id := r.ID()
	dst, _ := netip.AddrFromSlice(id.LocalAddress.AsSlice())
	switch {
	case dst == vpnGateway && id.LocalPort != 53:
		return false
	case id.LocalPort != 53 || vpnPrefix.Contains(dst) && dst != vpnGateway:
		return v.acceptPackets(c, r, dst)
	}
	// DNS is answered here; with an exit node, also what an app asks a public server.
	select {
	case v.dnsSlots <- struct{}{}:
	default:
		return true // the resolver retries; machine connections keep their own pool
	}
	release := func() { <-v.dnsSlots }
	var wq waiter.Queue
	ep, err := r.CreateEndpoint(&wq)
	if err != nil {
		release()
		return true
	}
	conn := gonet.NewUDPConn(&wq, ep)
	v.wg.Add(1)
	go func() {
		defer v.wg.Done()
		defer release()
		v.dns.serveUDP(v.ctx, conn)
	}()
	return true
}
