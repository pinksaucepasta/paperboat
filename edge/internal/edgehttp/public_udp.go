package edgehttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/handover"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
)

// publicUDP serves the public UDP ports of this edge. Each port has one socket. Its packets go to the machine that
// holds the tunnel (udpRoute), or to the edge that does (udpForward). It lives and reconciles with PublicTCPListeners.
type publicUDP struct {
	owner  *PublicTCPListeners
	shared *udpflow.Shared
	listen func(network, address string) (net.PacketConn, error)
	mu     sync.Mutex
	ports  map[uint16]*udpPort
	// inherited are the clients the process this one replaced had proven, by port.
	inherited map[uint16][]netip.AddrPort
}

// udpBack is where the packets of a port's clients go.
type udpBack interface {
	inbound(client netip.AddrPort, payload []byte)
	ready() bool // it has a channel now
	table() *udpflow.Table
	run(context.Context)
}

type udpSocket interface {
	net.PacketConn
	ReadFromUDPAddrPort([]byte) (int, netip.AddrPort, error)
	WriteToUDPAddrPort([]byte, netip.AddrPort) (int, error)
}

type udpPort struct {
	number     uint16
	listenerID string             // of the local decision; empty for a port this edge only forwards
	from       nodemesh.EntryPort // the tunnel another edge holds, for a port this edge only forwards
	conn       udpSocket
	back       atomic.Pointer[udpBack]
	stopBack   context.CancelFunc
	closed     chan struct{}
	// preparedUntil keeps a port bound for a staged assignment until its decision arrives.
	preparedUntil time.Time
}

func newPublicUDP(owner *PublicTCPListeners) *publicUDP {
	return &publicUDP{owner: owner, shared: udpflow.NewShared(udpflow.DefaultLimits()), listen: handover.ListenPacket, ports: map[uint16]*udpPort{}}
}

// prepare binds the socket of a staged assignment before the route is reported ready.
func (u *publicUDP) prepare(rule route.RouteRule) error {
	if rule.PublicTCPListenerID == "" || !edgeports.PublicTCP(int(rule.PublicTCPPort)) {
		return errors.New("public UDP listener assignment is invalid")
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	port := u.ports[rule.PublicTCPPort]
	if port == nil {
		var err error
		if port, err = u.bind(rule.PublicTCPPort); err != nil {
			return err
		}
	}
	port.preparedUntil = time.Now().Add(2 * u.owner.cfg.Interval)
	return nil
}

// bind opens a port's socket and starts its reader. Caller holds u.mu.
func (u *publicUDP) bind(number uint16) (*udpPort, error) {
	conn, err := u.listen("udp", net.JoinHostPort(u.owner.cfg.ListenHost, strconv.Itoa(int(number))))
	if err != nil {
		return nil, fmt.Errorf("bind public UDP port %d: %w", number, err)
	}
	socket, ok := conn.(udpSocket)
	if !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("bind public UDP port %d: not a UDP socket", number)
	}
	if buffered, ok := conn.(interface{ SetReadBuffer(int) error }); ok {
		_ = buffered.SetReadBuffer(1 << 20) // as much as the host allows; a burst waits here instead of being lost
	}
	port := &udpPort{number: number, conn: socket, closed: make(chan struct{})}
	u.ports[number] = port
	u.owner.streams.Add(1)
	go func() {
		defer safego.Report()
		defer u.owner.streams.Done()
		port.read()
	}()
	return port, nil
}

// reconcile makes the ports match this edge's decisions, plus the ports other edges hold tunnels for.
func (u *publicUDP) reconcile(ctx context.Context, decisions []connectorprotocol.IngressDecision, forwarded []nodemesh.EntryPort) error {
	desired := map[uint16]connectorprotocol.IngressDecision{}
	now := time.Now()
	for _, d := range decisions {
		b := d.Binding
		if b.Protocol != "udp" || b.Audience != "public" || !edgeports.PublicTCP(int(b.PublicPort)) || d.Validate(now.UTC()) != nil || !u.owner.entry(b.Entry) {
			continue
		}
		// The database gives a number to one tunnel, so two decisions of one port are two carriers of one route.
		if current, ok := desired[b.PublicPort]; !ok || d.AssignmentGeneration > current.AssignmentGeneration {
			desired[b.PublicPort] = d
		}
	}
	remote := make(map[uint16]nodemesh.EntryPort, len(forwarded))
	for _, port := range forwarded {
		if _, local := desired[port.Port]; !local {
			remote[port.Port] = port
		}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.inherit()
	for number, port := range u.ports {
		if _, local := desired[number]; !local && remote[number].Port == 0 && !now.Before(port.preparedUntil) {
			u.drop(port)
		}
	}
	var first error
	batch := 0
	ensure := func(number uint16) *udpPort {
		port := u.ports[number]
		if port == nil && batch < forwardBindBatch {
			batch++
			var err error
			if port, err = u.bind(number); err != nil && first == nil {
				first = err
			}
		}
		return port
	}
	for number, d := range desired {
		if port := ensure(number); port != nil && port.listenerID != d.Binding.ListenerID {
			port.listenerID, port.from, port.preparedUntil = d.Binding.ListenerID, nodemesh.EntryPort{}, time.Time{}
			u.attach(port, newUDPRoute(u, d, port.write))
		}
	}
	for number, from := range remote {
		if port := ensure(number); port != nil && (port.back.Load() == nil || port.from != from) {
			port.listenerID, port.from = "", from
			u.attach(port, newUDPForward(u, from, port.write))
		}
	}
	return first
}

// attach points a port at where its packets go from now on. Caller holds u.mu.
func (u *publicUDP) attach(port *udpPort, back udpBack) {
	trusted := u.inherited[port.number]
	delete(u.inherited, port.number)
	if old := port.back.Load(); old != nil {
		trusted = append(trusted, (*old).table().Proven()...)
	}
	back.table().Trust(trusted, time.Now())
	if port.stopBack != nil {
		port.stopBack()
	}
	ctx, cancel := context.WithCancel(u.owner.ctx)
	port.stopBack = cancel
	port.back.Store(&back)
	u.owner.streams.Add(1)
	go func() {
		defer safego.Report()
		defer u.owner.streams.Done()
		back.run(ctx)
	}()
}

// drop closes a port and everything behind it. Caller holds u.mu.
func (u *publicUDP) drop(port *udpPort) {
	close(port.closed)
	_ = port.conn.Close()
	if port.stopBack != nil {
		port.stopBack()
	}
	delete(u.ports, port.number)
}

func (u *publicUDP) dropAll() {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, port := range u.ports {
		u.drop(port)
	}
}

// read passes the packets of a port's clients on until the port closes.
func (p *udpPort) read() {
	buffer := make([]byte, udpflow.MaxPacket+1)
	own := newOwnAddresses()
	for p.mayRead() {
		n, client, err := p.conn.ReadFromUDPAddrPort(buffer)
		if err != nil {
			select {
			case <-p.closed:
				return
			case <-time.After(5 * time.Millisecond): // an ICMP error of an earlier reply, or a passing lack of memory
				continue
			}
		}
		client = netip.AddrPortFrom(client.Addr().Unmap().WithZone(""), client.Port())
		back := p.back.Load()
		if n > udpflow.MaxPacket || back == nil || !validUDPClient(client) || own.has(client.Addr()) {
			continue
		}
		(*back).inbound(client, buffer[:n])
	}
}

// udpPatience is how long packets wait in the socket for a machine that is reconnecting; then they are stale, and read
// to be dropped.
const udpPatience = 2 * time.Second

// mayRead waits until this process should take the port's next packet. During an edge handover both processes hold the
// socket: the one with a channel to the machine reads it. It is false once the port is closed.
func (p *udpPort) mayRead() bool {
	started := time.Now()
	for {
		select {
		case <-p.closed:
			return false
		default:
		}
		if back := p.back.Load(); back != nil && (*back).ready() {
			return true
		}
		if time.Since(started) > udpPatience && isClosed(handover.UDPReady()) && !isClosed(handover.Released()) {
			return true
		}
		select {
		case <-p.closed:
			return false
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func isClosed(signal <-chan struct{}) bool {
	select {
	case <-signal:
		return true
	default:
		return false
	}
}

func (p *udpPort) write(client netip.AddrPort, payload []byte) bool {
	_, err := p.conn.WriteToUDPAddrPort(payload, client)
	return err == nil
}

// validUDPClient refuses senders that cannot be a client: a reply to them goes nowhere, to many, or to this host.
func validUDPClient(client netip.AddrPort) bool {
	a := client.Addr()
	return client.Port() != 0 && a.IsValid() && !a.IsUnspecified() && !a.IsMulticast() && !a.IsLinkLocalUnicast() && a != netip.AddrFrom4([4]byte{255, 255, 255, 255})
}

// ownAddresses are this host's addresses on its network. A forged packet from one of them would make two tunnels answer
// each other forever. Loopback stays allowed: only this host itself can send from it.
type ownAddresses struct {
	at  time.Time
	set map[netip.Addr]bool
}

func newOwnAddresses() *ownAddresses { return &ownAddresses{} }

func (o *ownAddresses) has(a netip.Addr) bool {
	if a.IsLoopback() {
		return false
	}
	if now := time.Now(); now.Sub(o.at) > time.Minute {
		o.at, o.set = now, map[netip.Addr]bool{}
		if addresses, err := net.InterfaceAddrs(); err == nil {
			for _, address := range addresses {
				if prefix, err := netip.ParsePrefix(address.String()); err == nil {
					o.set[prefix.Addr().Unmap()] = true
				}
			}
		}
	}
	return o.set[a]
}

// provenFile hands the proven clients to the process that replaces this one. It never sees the exchange that proved
// them, and would hold their downloads to the allowance of a stranger.
const provenFile = "udp-clients.json"

// run saves the clients when this process hands over (its replacement may serve some of them at once).
func (u *publicUDP) run(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-handover.Released():
		u.save()
	}
}

func (u *publicUDP) save() {
	if u.owner.cfg.StateDir == "" {
		return
	}
	u.mu.Lock()
	clients := map[uint16][]netip.AddrPort{}
	for number, port := range u.ports {
		if back := port.back.Load(); back != nil {
			if proven := (*back).table().Proven(); len(proven) > 0 {
				clients[number] = proven
			}
		}
	}
	u.mu.Unlock()
	raw, err := json.Marshal(clients)
	if err == nil && len(clients) > 0 {
		path := filepath.Join(u.owner.cfg.StateDir, provenFile)
		if err = os.WriteFile(path+".new", raw, 0o600); err == nil {
			err = os.Rename(path+".new", path)
		}
	}
	u.owner.observe(context.Background(), "public_udp_clients", err)
}

// inherit takes what the replaced process saved, if it did a moment ago. Caller holds u.mu.
func (u *publicUDP) inherit() {
	if u.owner.cfg.StateDir == "" || isClosed(handover.Released()) {
		return
	}
	path := filepath.Join(u.owner.cfg.StateDir, provenFile)
	info, err := os.Stat(path)
	if err != nil {
		return
	}
	raw, err := os.ReadFile(path)
	_ = os.Remove(path)
	var clients map[uint16][]netip.AddrPort
	if err != nil || time.Since(info.ModTime()) > udpflow.DefaultLimits().Idle || json.Unmarshal(raw, &clients) != nil {
		return
	}
	for number, port := range u.ports {
		if back := port.back.Load(); back != nil && clients[number] != nil {
			(*back).table().Trust(clients[number], time.Now())
			delete(clients, number)
		}
	}
	u.inherited = clients
}
