//go:build linux

package appcore

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/udplink"
	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"
)

// UDP to a machine's port, a published LAN host or, through the exit node, a public address. An app's packets to one
// target share one link (udplink), whatever number of sockets it sends from: a resolver uses a new one per question, and
// each must not cost a grant.
const (
	maxUDPLinks       = 256 // targets at once
	maxUDPLinkClients = 256 // app sockets of one target; the longest silent makes room
)

// udpClientIdle is how long an app's socket is kept after its last packet either way, udpClientOnce when it sent only one.
var (
	udpClientIdle = udpflow.DefaultLimits().Idle
	udpClientOnce = udpflow.DefaultLimits().IdleFirstPacket
)

type udpLinks struct {
	mu      sync.Mutex
	targets map[string]*udpTarget
}

type udpTarget struct {
	key     string
	link    *udplink.Link
	clients map[netip.AddrPort]*udpClient
	free    func()
}

type udpClient struct {
	address netip.AddrPort
	conn    *gonet.UDPConn
	last    time.Time
	sent    int
}

// openUDPTarget is what reaches a UDP target: its key, its machine or host for the per-machine bound (empty through the
// exit node, which counts against the targets only), and what opens its channel. ok is false for one that is refused at once.
func (v *vpnStack) openUDPTarget(c *Core, dst netip.Addr, port int) (key, owner string, open udplink.Open, ok bool) {
	if !vpnPrefix.Contains(dst) {
		host, known := lanaddr.Reached(dst).String(), true
		if exitNamePrefix.Contains(dst) {
			host, known = v.exitNames.name(dst)
		}
		router := v.gateway.routes()
		if !known || !router.ExitUsable(host) {
			return "", "", nil, false
		}
		return "exit " + net.JoinHostPort(host, strconv.Itoa(port)), "", func(ctx context.Context, handler udpflow.Handler) (udplink.Packets, error) {
			return router.OpenLANPackets(ctx, host, uint16(port), handler)
		}, true
	}
	if host, service := c.inventory.lanAt(dst); service {
		return host.id + " " + strconv.Itoa(port), host.id, func(ctx context.Context, handler udpflow.Handler) (udplink.Packets, error) {
			return v.gateway.routes().OpenServicePackets(ctx, host.id, uint16(port), handler)
		}, host.online
	}
	m, found := c.inventory.machineAt(dst)
	if !found || !m.Online {
		return "", "", nil, false
	}
	if listed, known := c.inventory.announcesUDP(m.ID, port); known && !listed {
		go func() { // one that started since is there for the app's next packet
			defer safego.Report()
			v.listing.await(v.ctx, func() bool { listed, known := c.inventory.announcesUDP(m.ID, port); return listed || !known })
		}()
		return "", "", nil, false
	}
	return m.ID + " " + strconv.Itoa(port), m.ID, func(ctx context.Context, handler udpflow.Handler) (udplink.Packets, error) {
		return v.gateway.openPackets(ctx, m.ID, port, handler)
	}, true
}

// acceptPackets takes a new app socket's packets to dst; false answers it with "port unreachable".
func (v *vpnStack) acceptPackets(c *Core, r *udp.ForwarderRequest, dst netip.Addr) bool {
	id := r.ID()
	port := int(id.LocalPort)
	key, owner, open, ok := v.openUDPTarget(c, dst, port)
	if !ok || owner != "" && v.guard.refused(owner, udpGuardPort(port)) {
		return false
	}
	var wq waiter.Queue
	ep, err := r.CreateEndpoint(&wq)
	if err != nil {
		return true
	}
	source, _ := netip.AddrFromSlice(id.RemoteAddress.AsSlice())
	client := &udpClient{address: netip.AddrPortFrom(source.Unmap(), id.RemotePort), conn: gonet.NewUDPConn(&wq, ep), last: time.Now()}
	target := v.udp.join(key, client, func() *udpTarget { return v.newUDPTarget(owner, port, open) })
	if target == nil { // over a bound: lost, as in any full queue
		_ = client.conn.Close()
		return true
	}
	v.wg.Add(1)
	go func() {
		defer v.wg.Done()
		defer safego.Report()
		defer v.udp.leave(target, client)
		stop := context.AfterFunc(v.ctx, func() { _ = client.conn.Close() })
		defer stop()
		v.udp.read(target, client)
	}()
	return true
}

// udpGuardPort keeps a refused UDP port apart from the TCP port of the same number in the flow guard.
func udpGuardPort(port int) int { return -port }

// newUDPTarget is a link to a target, or nil when its machine has as many as it may.
func (v *vpnStack) newUDPTarget(owner string, port int, open udplink.Open) *udpTarget {
	free := func() {}
	if owner != "" {
		if !v.guard.admit(owner) {
			return nil
		}
		free = func() { v.guard.done(owner) }
	}
	target := &udpTarget{clients: map[netip.AddrPort]*udpClient{}, free: free}
	target.link = udplink.New(v.ctx, func(ctx context.Context, handler udpflow.Handler) (udplink.Packets, error) {
		packets, err := open(ctx, handler)
		var refused *api.APIError
		if owner != "" && (errors.As(err, &refused) && refused.Code == "machine_offline" || errors.Is(err, tunnellease.ErrPrivateTCPAccessForbidden) || errors.Is(err, lanroute.ErrNoAccess) || errors.Is(err, lanroute.ErrNotPublished)) {
			v.guard.refuse(owner, udpGuardPort(port))
		}
		return packets, err
	}, func(address netip.AddrPort, payload []byte) { v.udp.answer(target, address, payload) }, nil)
	return target
}

// join adds an app's socket to its target, opening the target for the first one. Nil: a bound is reached.
func (u *udpLinks) join(key string, client *udpClient, open func() *udpTarget) *udpTarget {
	u.mu.Lock()
	defer u.mu.Unlock()
	target := u.targets[key]
	if target == nil {
		if len(u.targets) >= maxUDPLinks {
			return nil
		}
		if target = open(); target == nil {
			return nil
		}
		target.key = key
		if u.targets == nil {
			u.targets = map[string]*udpTarget{}
		}
		u.targets[key] = target
	}
	if len(target.clients) >= maxUDPLinkClients {
		var silent *udpClient
		for _, other := range target.clients {
			if silent == nil || other.last.Before(silent.last) {
				silent = other
			}
		}
		delete(target.clients, silent.address)
		_ = silent.conn.Close()
	}
	target.clients[client.address] = client
	return target
}

// leave closes an app's socket, and its target's link with the last one.
func (u *udpLinks) leave(target *udpTarget, client *udpClient) {
	_ = client.conn.Close()
	u.mu.Lock()
	defer u.mu.Unlock()
	if target.clients[client.address] == client {
		delete(target.clients, client.address)
	}
	if len(target.clients) == 0 && u.targets[target.key] == target {
		delete(u.targets, target.key)
		target.link.Close()
		target.free()
	}
}

func (u *udpLinks) answer(target *udpTarget, address netip.AddrPort, payload []byte) {
	u.mu.Lock()
	client := target.clients[address]
	if client != nil {
		client.last = time.Now()
	}
	u.mu.Unlock()
	if client != nil {
		_, _ = client.conn.Write(payload)
	}
}

// read sends what an app's socket sends until the socket ends or falls silent.
func (u *udpLinks) read(target *udpTarget, client *udpClient) {
	buffer := make([]byte, udpflow.MaxPacket)
	for {
		u.mu.Lock()
		idle := udpClientIdle
		if client.sent <= 1 {
			idle = udpClientOnce
		}
		until := client.last.Add(idle)
		u.mu.Unlock()
		_ = client.conn.SetReadDeadline(until)
		n, err := client.conn.Read(buffer)
		var timeout net.Error
		switch {
		case err == nil:
			u.mu.Lock()
			client.last = time.Now()
			client.sent++
			u.mu.Unlock()
			target.link.Send(client.address, buffer[:n])
		case errors.As(err, &timeout) && timeout.Timeout():
			u.mu.Lock()
			silent := client.last.Add(idle).Before(time.Now())
			u.mu.Unlock()
			if silent {
				return
			}
		default:
			return
		}
	}
}
