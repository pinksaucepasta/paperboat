package tunnelmanager

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/connector"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hoststate"
	"github.com/pinksaucepasta/paperboat/cli/internal/neterr"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
)

const (
	// udpClients bounds the local sockets of this machine's UDP routes, one per client.
	udpClients = 4096
	// udpClientGrace keeps a socket a little longer than the edge keeps the client.
	udpClientGrace = 5 * time.Second
)

// UDPOrigins holds the local sockets of this machine's public UDP routes: one per client, so the service sees each client
// as its own address and port. They outlive the carriers. A client keeps its socket when the machine reconnects or its
// packets arrive through another edge, and a game or a QUIC connection does not notice.
type UDPOrigins struct {
	mu      sync.Mutex
	origins map[string]*udpOrigin // by route
	clients int
	viewers map[string]int // private clients, by viewer
}

type udpOrigin struct {
	set   *UDPOrigins
	route hoststate.TunnelConfigRoute
	idle  time.Duration
	dial  func(netip.AddrPort) (net.Conn, error)
	limit int // clients of this route

	mu       sync.Mutex
	users    int // private: channels being served
	viewer   string
	address  netip.AddrPort
	fallback netip.AddrPort // the other loopback address of "localhost"
	clients  map[netip.AddrPort]*udpClient
	channels []udpEdgeChannel // newest last
	closed   bool

	refused atomic.Bool // the last thing heard from the service's port was a refusal
}

type udpEdgeChannel struct {
	edge    string
	channel *udpflow.Channel
}

type udpClient struct {
	address netip.AddrPort
	conn    net.Conn
	again   bool // it has sent more than one packet
	last    time.Time
	from    udpEdgeChannel // where its last packet came from
}

// Keep closes the routes that are not in routes or changed. Reconnecting does not pass here.
func (u *UDPOrigins) Keep(routes map[string]hoststate.TunnelConfigRoute) {
	u.mu.Lock()
	var gone []*udpOrigin
	for id, origin := range u.origins {
		if route, ok := routes[id]; !ok || !sameUDPOrigin(route, origin.route) {
			gone = append(gone, origin)
			delete(u.origins, id)
		}
	}
	u.mu.Unlock()
	for _, origin := range gone {
		origin.close()
	}
}

func sameUDPOrigin(a, b hoststate.TunnelConfigRoute) bool {
	return a.OriginAddress == b.OriginAddress && a.IdleTimeoutMs == b.IdleTimeoutMs && a.ProxyProtocol == b.ProxyProtocol
}

func (u *UDPOrigins) origin(route hoststate.TunnelConfigRoute) *udpOrigin {
	u.mu.Lock()
	old := u.origins[route.ID]
	if old != nil && sameUDPOrigin(old.route, route) {
		u.mu.Unlock()
		return old
	}
	origin := &udpOrigin{set: u, route: route, idle: time.Duration(route.IdleTimeoutMs) * time.Millisecond, dial: dialUDP, limit: udpClients, clients: map[netip.AddrPort]*udpClient{}}
	if u.origins == nil {
		u.origins = map[string]*udpOrigin{}
	}
	u.origins[route.ID] = origin
	u.mu.Unlock()
	if old != nil {
		old.close()
	}
	return origin
}

func dialUDP(address netip.AddrPort) (net.Conn, error) {
	return net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(address))
}

// ErrUDPRefused is what an origin check of a UDP route reports when nothing listens on its port.
var ErrUDPRefused = errors.Join(ErrOriginUnavailable, syscall.ECONNREFUSED)

// ErrUDPOverTCP is what an origin check reports of a UDP route that works, but over the machine's TCP connection.
var ErrUDPOverTCP = errors.New("UDP packets travel over TCP")

// Check reports what live traffic showed of a route's service. UDP has no connect to probe with, and a made-up packet could
// upset the service.
func (u *UDPOrigins) Check(routeID string) error {
	u.mu.Lock()
	origin := u.origins[routeID]
	u.mu.Unlock()
	if origin != nil && origin.refused.Load() {
		return ErrUDPRefused
	}
	if origin != nil {
		origin.mu.Lock()
		defer origin.mu.Unlock()
		for _, c := range origin.channels {
			if !c.channel.Datagrams() {
				return ErrUDPOverTCP
			}
		}
	}
	return nil
}

// Serve carries the clients of one edge until ctx or the stream ends.
func (u *UDPOrigins) Serve(ctx context.Context, stream *connector.DataCarrierStream, open connectorprotocol.StreamOpen, route hoststate.TunnelConfigRoute) error {
	mux := stream.Datagrams()
	if mux == nil {
		stream.PreferDatagrams()
	}
	return u.serve(ctx, stream, mux, stream.EdgeTarget().EdgeID, udpflow.IDOf(open.RequestID), route)
}

const (
	// privateUDPClients bounds the sockets of one viewer on one private port.
	privateUDPClients = 512
	// viewerUDPClients bounds them over all of a viewer's ports, so that one viewer cannot use up the machine's.
	viewerUDPClients = 1024
	// privateUDPGrace keeps them while the viewer opens its next channel: a new network, or a new credential.
	privateUDPGrace = 30 * time.Second
)

// PrivateUDP is one viewer's use of one private UDP port of this machine or its network.
type PrivateUDP struct {
	Viewer  string         // the user
	Key     string         // the viewer's session and the target
	Address netip.AddrPort // admitted and checked
	Dial    func(netip.AddrPort) (net.Conn, error)
	Count   func(bytes int, upload bool) // may be nil
}

// ServePrivate carries the packets of one viewer's channel until ctx or the stream ends. Private and public UDP share the
// sockets' rules: one per client, so the service tells them apart and answers each.
func (u *UDPOrigins) ServePrivate(ctx context.Context, stream io.ReadWriteCloser, mux *udpflow.Mux, id udpflow.ID, p PrivateUDP) error {
	route := hoststate.TunnelConfigRoute{ID: p.Key, OriginAddress: p.Address.String(), IdleTimeoutMs: int32(udpflow.DefaultLimits().Idle.Milliseconds())}
	origin := u.origin(route)
	for !origin.use(p) { // its grace just ended
		u.remove(p.Key, origin)
		origin = u.origin(route)
	}
	defer func() {
		origin.mu.Lock()
		origin.users--
		origin.mu.Unlock()
		time.AfterFunc(privateUDPGrace, func() {
			if origin.closeUnused() {
				u.remove(p.Key, origin)
			}
		})
	}()
	return u.carry(ctx, stream, mux, "", id, origin, p.Count)
}

func (o *udpOrigin) use(p PrivateUDP) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return false
	}
	o.users++
	o.viewer, o.dial, o.limit, o.address = p.Viewer, p.Dial, privateUDPClients, p.Address
	return true
}

func (o *udpOrigin) closeUnused() bool {
	o.mu.Lock()
	unused := o.users == 0
	o.closed = o.closed || unused
	o.mu.Unlock()
	if unused {
		o.close()
	}
	return unused
}

func (u *UDPOrigins) remove(key string, origin *udpOrigin) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.origins[key] == origin {
		delete(u.origins, key)
	}
}

func (u *UDPOrigins) serve(ctx context.Context, stream io.ReadWriteCloser, mux *udpflow.Mux, edge string, id udpflow.ID, route hoststate.TunnelConfigRoute) error {
	origin := u.origin(route)
	if err := origin.resolve(ctx); err != nil {
		return err
	}
	return u.carry(ctx, stream, mux, edge, id, origin, nil)
}

func (u *UDPOrigins) carry(ctx context.Context, stream io.ReadWriteCloser, mux *udpflow.Mux, edge string, id udpflow.ID, origin *udpOrigin, count func(int, bool)) error {
	var sent func(int)
	if count != nil {
		sent = func(bytes int) { count(bytes, false) }
	}
	from := udpEdgeChannel{edge: edge}
	var ready sync.WaitGroup // the handler may run before Accept returns the channel it answers on
	ready.Add(1)
	channel, err := udpflow.Accept(stream, mux, id, func(client netip.AddrPort, payload []byte) {
		ready.Wait()
		if count != nil {
			count(len(payload), true)
		}
		origin.deliver(from, client, payload)
	}, sent)
	from.channel = channel
	ready.Done()
	if err != nil {
		return err
	}
	defer channel.Close()
	origin.attach(from)
	defer origin.detach(from)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-channel.Done():
			return nil
		case now := <-ticker.C:
			origin.expire(now)
		}
	}
}

// resolve sets where the service is. Every new channel asks again, so a changed name is followed.
func (o *udpOrigin) resolve(ctx context.Context) error {
	host, port, err := net.SplitHostPort(o.route.OriginAddress)
	if err != nil {
		return errors.Join(ErrInvalidConfig, err)
	}
	fallback := netip.AddrPort{}
	if strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
		fallback, _ = netip.ParseAddrPort(net.JoinHostPort("::1", port))
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(o.route.ConnectTimeoutMs)*time.Millisecond)
	defer cancel()
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(addresses) == 0 {
		return errors.Join(ErrOriginUnavailable, err)
	}
	number, err := net.DefaultResolver.LookupPort(ctx, "udp", port)
	if err != nil {
		return errors.Join(ErrInvalidConfig, err)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.fallback == fallback && o.address.IsValid() && fallback.IsValid() {
		return nil // localhost may already have switched to its other address
	}
	o.address, o.fallback = netip.AddrPortFrom(addresses[0].Unmap(), uint16(number)), fallback
	return nil
}

func (o *udpOrigin) attach(from udpEdgeChannel) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.channels = append(o.channels, from)
}

func (o *udpOrigin) detach(from udpEdgeChannel) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for i, c := range o.channels {
		if c == from {
			o.channels = append(o.channels[:i:i], o.channels[i+1:]...)
			return
		}
	}
}

// deliver hands a client's packet to the service.
func (o *udpOrigin) deliver(from udpEdgeChannel, address netip.AddrPort, payload []byte) {
	o.mu.Lock()
	client := o.clients[address]
	first := client == nil
	if first {
		if client = o.open(address); client == nil {
			o.mu.Unlock()
			return
		}
	} else {
		client.again = true
	}
	client.last, client.from = time.Now(), from
	target := o.address
	o.mu.Unlock()
	if o.route.ProxyProtocol == "every" || o.route.ProxyProtocol == "first" && first {
		payload = append(proxyV2Datagram(address, target), payload...)
	}
	if _, err := client.conn.Write(payload); neterr.Refused(err) {
		o.refusedBy(client)
	}
}

// open makes a client's socket. Caller holds o.mu.
func (o *udpOrigin) open(address netip.AddrPort) *udpClient {
	if o.closed || !o.address.IsValid() {
		return nil
	}
	if len(o.clients) >= o.limit {
		o.evict()
	}
	if !o.set.take(o.viewer) {
		if !o.evict() || !o.set.take(o.viewer) {
			return nil
		}
	}
	conn, err := o.dial(o.address)
	if err != nil {
		o.set.give(o.viewer)
		return nil
	}
	client := &udpClient{address: address, conn: conn}
	o.clients[address] = client
	go func() {
		defer safego.Report()
		o.replies(client)
	}()
	return client
}

// take counts one more client; viewer is empty for public routes.
func (u *UDPOrigins) take(viewer string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.clients >= udpClients || viewer != "" && u.viewers[viewer] >= viewerUDPClients {
		return false
	}
	u.clients++
	if viewer != "" {
		if u.viewers == nil {
			u.viewers = map[string]int{}
		}
		u.viewers[viewer]++
	}
	return true
}

func (u *UDPOrigins) give(viewer string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.clients--
	if viewer == "" {
		return
	}
	if u.viewers[viewer]--; u.viewers[viewer] == 0 {
		delete(u.viewers, viewer)
	}
}

// evict drops the route's client that is missed least: one that sent a single packet if there is any, the longest silent
// of them. Caller holds o.mu.
func (o *udpOrigin) evict() bool {
	var victim *udpClient
	for _, client := range o.clients {
		if victim == nil || !client.again && victim.again || client.again == victim.again && client.last.Before(victim.last) {
			victim = client
		}
	}
	if victim != nil {
		o.drop(victim)
	}
	return victim != nil
}

// drop closes a client's socket; replies then ends. Caller holds o.mu.
func (o *udpOrigin) drop(client *udpClient) {
	if o.clients[client.address] == client {
		delete(o.clients, client.address)
		_ = client.conn.Close()
		o.set.give(o.viewer)
	}
}

func (o *udpOrigin) expire(now time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, client := range o.clients {
		if now.Sub(client.last) > o.idle+udpClientGrace {
			o.drop(client)
		}
	}
}

func (o *udpOrigin) close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.closed = true
	for _, client := range o.clients {
		o.drop(client)
	}
}

// replies sends what the service answers a client back to where the client's last packet came from.
func (o *udpOrigin) replies(client *udpClient) {
	buffer := make([]byte, udpflow.MaxPacket)
	for {
		n, err := client.conn.Read(buffer)
		if err != nil {
			switch {
			case errors.Is(err, net.ErrClosed):
				return
			case neterr.Refused(err):
				o.refusedBy(client)
			default:
				// Passing (no memory, no route); an idle client's socket closes anyway.
				//paperboat:allow-source-policy sleep owner=tunnelmanager reason=bounded-pause-after-a-passing-socket-error
				time.Sleep(10 * time.Millisecond)
			}
			continue
		}
		o.refused.Store(false)
		if channel := o.back(client); channel != nil {
			channel.Send(client.address, buffer[:n])
		}
	}
}

// back is the channel to a client: the one its last packet came on, or the newest of the same edge once that one ended.
func (o *udpOrigin) back(client *udpClient) *udpflow.Channel {
	o.mu.Lock()
	defer o.mu.Unlock()
	select {
	case <-client.from.channel.Done():
	default:
		return client.from.channel
	}
	for i := len(o.channels) - 1; i >= 0; i-- {
		if o.channels[i].edge == client.from.edge {
			client.from = o.channels[i]
			return client.from.channel
		}
	}
	return nil
}

// refusedBy notes that nothing listens on the port the client's socket uses. The socket stays: the service may be restarting,
// and the client then keeps its address. For "localhost" the client's next packet tries the other loopback address.
func (o *udpOrigin) refusedBy(client *udpClient) {
	o.refused.Store(true)
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.fallback.IsValid() && client.conn.RemoteAddr().(*net.UDPAddr).AddrPort() == o.address {
		o.address, o.fallback = o.fallback, o.address
		o.drop(client)
	}
}

var proxyV2Signature = []byte("\r\n\r\n\x00\r\nQUIT\n")

// proxyV2Datagram is the PROXY protocol v2 header for a UDP packet from client
// (https://www.haproxy.org/download/2.8/doc/proxy-protocol.txt, section 2.2). The destination is the local service: the
// machine does not see which address of the edge the client used.
func proxyV2Datagram(client, target netip.AddrPort) []byte {
	source, destination := client.Addr(), target.Addr()
	family := byte(0x12) // IPv4, datagram
	if source.Is6() {
		family = 0x22
		destination = netip.AddrFrom16(destination.As16())
	} else if !destination.Is4() {
		destination = netip.IPv4Unspecified()
	}
	header := append(append([]byte(nil), proxyV2Signature...), 0x21, family)
	addresses := append(source.AsSlice(), destination.AsSlice()...)
	header = binary.BigEndian.AppendUint16(header, uint16(len(addresses)+4))
	header = append(header, addresses...)
	header = binary.BigEndian.AppendUint16(header, client.Port())
	return binary.BigEndian.AppendUint16(header, target.Port())
}
