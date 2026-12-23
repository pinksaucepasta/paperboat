package edgehttp

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"slices"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/forward"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
)

// udpForwarder opens a channel to the edge that holds the tunnel of a public UDP port (forward.Mesh).
type udpForwarder interface {
	UDPPorts() []nodemesh.EntryPort
	ForwardUDP(ctx context.Context, port nodemesh.EntryPort, trusted []netip.AddrPort, handler udpflow.Handler) (*udpflow.Channel, error)
}

// udpForward carries the packets of a port whose tunnel another edge holds. The holder applies the owner's rules and
// counts the bytes; this edge keeps the limits that protect the address owners behind forged packets.
type udpForward struct {
	owner   *PublicTCPListeners
	port    nodemesh.EntryPort
	flows   *udpflow.Table
	reply   func(client netip.AddrPort, payload []byte) bool
	channel atomic.Pointer[udpflow.Channel]
}

func newUDPForward(u *publicUDP, port nodemesh.EntryPort, reply func(netip.AddrPort, []byte) bool) *udpForward {
	// The holder knows the route's idle time; here only the longest one a route can have bounds a silent client.
	return &udpForward{owner: u.owner, port: port, reply: reply, flows: udpflow.NewTable(u.shared, time.Hour)}
}

func (f *udpForward) table() *udpflow.Table { return f.flows }
func (f *udpForward) ready() bool           { return f.channel.Load() != nil }

func (f *udpForward) inbound(client netip.AddrPort, payload []byte) {
	if channel := f.channel.Load(); channel != nil && f.flows.Inbound(client, payload, time.Now()) == udpflow.Pass {
		channel.Send(client, payload)
	}
}

func (f *udpForward) outbound(client netip.AddrPort, payload []byte) {
	if f.flows.Outbound(client, payload, time.Now()) == udpflow.Pass {
		f.reply(client, payload)
	}
}

// datagramRetry is how often a channel on the slower stream tries for datagrams again.
const datagramRetry = time.Minute

func (f *udpForward) run(ctx context.Context) {
	defer func() {
		if channel := f.channel.Swap(nil); channel != nil {
			_ = channel.Close()
		}
		f.flows.Close(time.Now())
	}()
	var reported bool
	for wait := time.Duration(0); ; {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		channel, err := f.open(ctx)
		if err != nil && !reported && !errors.Is(err, forward.ErrNoHolder) {
			f.owner.observe(ctx, forward.StageOpen, err)
		}
		reported = err != nil
		if old := f.channel.Load(); err != nil && old == nil {
			wait = min(max(2*wait, 100*time.Millisecond), 2*time.Second)
			continue
		} else if err == nil && old != nil && !channel.Datagrams() {
			_ = channel.Close() // still no datagrams: nothing gained
		} else if err == nil {
			f.channel.Store(channel)
			if old != nil {
				time.AfterFunc(udpOverlap, func() { _ = old.Close() })
			}
		}
		wait = 0
		f.watch(ctx, f.channel.Load())
	}
}

func (f *udpForward) open(ctx context.Context) (*udpflow.Channel, error) {
	f.owner.mu.Lock()
	hooks := f.owner.forwarding
	f.owner.mu.Unlock()
	if hooks == nil {
		return nil, forward.ErrNoHolder
	}
	mesh, ok := hooks.Forwarder.(udpForwarder)
	if !ok {
		return nil, forward.ErrNoHolder
	}
	return mesh.ForwardUDP(ctx, f.port, f.flows.Proven(), f.outbound)
}

// watch returns when the channel ended, or when it is time to try for datagrams.
func (f *udpForward) watch(ctx context.Context, channel *udpflow.Channel) {
	ticker := time.NewTicker(udpWatch)
	defer ticker.Stop()
	started := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-channel.Done():
			f.channel.CompareAndSwap(channel, nil)
			return
		case <-ticker.C:
			f.flows.Expire(time.Now())
			if !channel.Datagrams() && time.Since(started) > datagramRetry {
				return
			}
		}
	}
}

// forwardedUDPPorts are the UDP ports of this edge's region that other edges hold tunnels for.
func (p *PublicTCPListeners) forwardedUDPPorts() []nodemesh.EntryPort {
	p.mu.Lock()
	hooks := p.forwarding
	p.mu.Unlock()
	if hooks == nil {
		return nil
	}
	mesh, ok := hooks.Forwarder.(udpForwarder)
	if !ok {
		return nil
	}
	return slices.DeleteFunc(mesh.UDPPorts(), func(port nodemesh.EntryPort) bool { return !p.entry(port.Entry) })
}

// InjectUDP serves the clients another edge has for a UDP tunnel this edge holds. Like InjectTCP it goes by this node's
// own decision, and refuses before the other edge is told it may send. On nil it owns stream.
func (p *PublicTCPListeners) InjectUDP(stream io.ReadWriteCloser, mux *udpflow.Mux, id udpflow.ID, port nodemesh.EntryPort, trusted []netip.AddrPort, accept func() error) error {
	p.mu.Lock()
	ctx := p.ctx
	p.mu.Unlock()
	if ctx == nil || ctx.Err() != nil {
		return forward.ErrDraining
	}
	decision, err := p.localUDPDecision(ctx, port)
	if err != nil {
		return err
	}
	if err := accept(); err != nil {
		return err
	}
	var channel atomic.Pointer[udpflow.Channel]
	route := newUDPRoute(p.udp, decision, func(client netip.AddrPort, payload []byte) bool {
		if c := channel.Load(); c != nil {
			c.Send(client, payload)
		}
		return true
	})
	route.flows.Trust(trusted, time.Now())
	opened, err := udpflow.Accept(stream, mux, id, func(client netip.AddrPort, payload []byte) {
		if validUDPClient(client) {
			route.inbound(client, payload)
		}
	}, nil)
	if err != nil {
		return err
	}
	channel.Store(opened)
	p.streams.Add(1)
	go func() {
		defer safego.Report()
		defer p.streams.Done()
		defer opened.Close()
		running, stop := context.WithCancel(ctx)
		defer stop()
		go func() {
			select {
			case <-opened.Done():
				stop()
			case <-running.Done():
			}
		}()
		route.run(running)
	}()
	return nil
}

func (p *PublicTCPListeners) localUDPDecision(ctx context.Context, port nodemesh.EntryPort) (best connectorprotocol.IngressDecision, err error) {
	snapshot, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	decisions, err := p.cfg.Authority.Snapshot(snapshot)
	if err != nil {
		return best, err
	}
	err = errNoPublicUDPTunnel
	for _, d := range decisions {
		if d.Binding.Protocol == "udp" && d.Binding.Audience == "public" && d.Binding.PublicPort == port.Port && d.Binding.Entry == port.Entry && edgeports.PublicTCP(int(port.Port)) &&
			d.Validate(time.Now().UTC()) == nil && p.cfg.Routes.carrierFor(d) && (err != nil || d.AssignmentGeneration > best.AssignmentGeneration) {
			best, err = d, nil
		}
	}
	return best, err
}

var errNoPublicUDPTunnel = errors.New("this node holds no public UDP tunnel for the port")
