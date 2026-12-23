package edgehttp

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	edgetelemetry "github.com/pinksaucepasta/paperboat/edge/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
)

const (
	// udpWatch is how often a route checks its authority and carrier, reports its bytes and forgets idle clients.
	udpWatch = time.Second
	// udpOverlap keeps the channel over the replaced carrier open for replies already on their way.
	udpOverlap = time.Second
)

// udpRoute carries the packets of one public UDP address between its clients and the machine, for the clients of this
// edge's socket or for those another edge forwards. It is where the owner's rules, limits and byte counts apply.
type udpRoute struct {
	owner   *PublicTCPListeners
	flows   *udpflow.Table
	reply   func(client netip.AddrPort, payload []byte) bool
	held    connectorprotocol.IngressDecision // what the route started with; run owns it
	live    atomic.Pointer[udpLive]
	allowed addressVerdicts

	in, out atomic.Uint64 // bytes not reported yet
	stuck   atomic.Bool   // the last report failed: nothing passes uncounted
	drops   [udpflow.Verdicts]atomic.Uint64
	slowed  atomic.Uint64 // dropped by the owner's bandwidth limit
	logged  time.Time
}

// udpLive is the channel in use and the authority it runs under.
type udpLive struct {
	channel  *udpflow.Channel
	server   *datacarrier.Server
	decision connectorprotocol.IngressDecision
	open     connectorprotocol.StreamOpen
	lease    *IngressLease
}

func newUDPRoute(u *publicUDP, d connectorprotocol.IngressDecision, reply func(netip.AddrPort, []byte) bool) *udpRoute {
	return &udpRoute{owner: u.owner, held: d, reply: reply, flows: udpflow.NewTable(u.shared, time.Duration(d.Binding.IdleTimeoutMS)*time.Millisecond)}
}

func (r *udpRoute) table() *udpflow.Table { return r.flows }
func (r *udpRoute) ready() bool           { return r.live.Load() != nil }

// inbound takes a client's packet to the machine.
func (r *udpRoute) inbound(client netip.AddrPort, payload []byte) {
	live := r.live.Load()
	if live == nil || r.stuck.Load() || !r.addressAllowed(live, client.Addr()) {
		return
	}
	if v := r.flows.Inbound(client, payload, time.Now()); v != udpflow.Pass {
		r.drops[v].Add(1)
		return
	}
	if !live.lease.AllowPacket(len(payload)) {
		r.slowed.Add(1)
		return
	}
	live.channel.Send(client, payload)
}

// outbound takes the service's packet to a client.
func (r *udpRoute) outbound(live *udpLive, client netip.AddrPort, payload []byte) {
	if r.stuck.Load() || !r.addressAllowed(live, client.Addr()) {
		return
	}
	if v := r.flows.Outbound(client, payload, time.Now()); v != udpflow.Pass {
		r.drops[v].Add(1)
		return
	}
	if !live.lease.AllowPacket(len(payload)) {
		r.slowed.Add(1)
		return
	}
	if r.reply(client, payload) {
		r.out.Add(uint64(len(payload)))
	}
}

func (r *udpRoute) addressAllowed(live *udpLive, client netip.Addr) bool {
	check := r.owner.cfg.Routes.addressAllowed
	return check == nil || r.allowed.of(client, func() bool { return check(live.decision.Binding.Hostname, client.String()) })
}

// addressVerdicts remembers the owner's IP rules for the clients of the last second.
type addressVerdicts struct {
	mu  sync.Mutex
	at  time.Time
	set map[netip.Addr]bool
}

func (v *addressVerdicts) of(client netip.Addr, check func() bool) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if now := time.Now(); now.Sub(v.at) > time.Second || len(v.set) >= 4096 {
		v.at, v.set = now, map[netip.Addr]bool{}
	}
	allowed, known := v.set[client]
	if !known {
		allowed = check()
		v.set[client] = allowed
	}
	return allowed
}

// run keeps a channel to the machine open until ctx ends: over a new carrier when the machine reconnected, and none
// while the tunnel is paused, revoked or over its plan (the authority then has no decision for it).
func (r *udpRoute) run(ctx context.Context) {
	defer func() {
		r.replace(nil)
		r.flows.Close(time.Now())
	}()
	var failure error
	for wait := time.Duration(0); ; {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		live, err := r.dial(ctx)
		if err != nil {
			if failure == nil && !errors.Is(err, ErrDataCarrierRouteUnavailable) && !errors.Is(err, connectorprotocol.ErrIngressDenied) {
				r.owner.observe(ctx, "public_udp_channel", err)
			}
			failure, wait = err, min(max(2*wait, 100*time.Millisecond), 2*time.Second)
			if r.live.Load() == nil {
				continue
			}
		} else {
			failure, wait = nil, 0
			r.replace(live)
		}
		if again := r.watch(ctx, r.live.Load()); again > wait {
			wait = again
		}
	}
}

// dial opens a channel under the authority's present decision.
func (r *udpRoute) dial(ctx context.Context) (*udpLive, error) {
	decision := r.owner.currentDecision(ctx, r.held)
	open := connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: decision.Binding.AccountID, TunnelID: decision.Binding.TunnelID, ConnectorID: decision.ConnectorID, SessionID: decision.SessionID, ProcessGeneration: decision.ProcessGeneration, Generation: decision.ConfigGeneration, RouteID: decision.Binding.RouteID, RequestID: "request_" + uuid.NewString(), Kind: connectorprotocol.UDPPublic}
	if decision.Validate(time.Now().UTC()) != nil {
		return nil, connectorprotocol.ErrIngressDenied
	}
	authority, err := resolvePublicTCPAuthority(ctx, r.owner.cfg.Authority.ResolveDecision, decision, open)
	if err != nil {
		return nil, err
	}
	routes := r.owner.cfg.Routes
	server := routes.serverFor(authority)
	if server == nil {
		return nil, ErrDataCarrierRouteUnavailable
	}
	openCtx, cancel := context.WithTimeout(ctx, defaultDataCarrierRouteOpenTimeout)
	defer cancel()
	stream, err := server.OpenLastResortStream(openCtx, ctx, open)
	if err != nil {
		return nil, errors.Join(ErrDataCarrierRouteTransport, err)
	}
	lease, err := routes.AcquireIngress(ctx, authority)
	if err != nil {
		_ = stream.Close()
		return nil, err
	}
	r.flows.SetIdle(time.Duration(authority.Binding.IdleTimeoutMS) * time.Millisecond)
	live := &udpLive{server: server, decision: authority, open: open, lease: lease}
	_ = stream.SetReadDeadline(time.Now().Add(defaultDataCarrierRouteOpenTimeout))
	live.channel, err = udpflow.Open(stream, server.Datagrams(), udpflow.IDOf(open.RequestID),
		func(client netip.AddrPort, payload []byte) { r.outbound(live, client, payload) },
		func(bytes int) { r.in.Add(uint64(bytes)) })
	if err != nil {
		lease.Release()
		return nil, errors.Join(ErrDataCarrierRouteTransport, err)
	}
	_ = stream.SetReadDeadline(time.Time{})
	return live, nil
}

// serverFor is the attached carrier a decision names, nil when there is none.
func (r *DataCarrierRouteRegistry) serverFor(d connectorprotocol.IngressDecision) *datacarrier.Server {
	if r == nil {
		return nil
	}
	identity := datacarrier.Identity{AccountID: d.Binding.AccountID, HostID: d.Binding.HostID, TunnelID: d.Binding.TunnelID, ConnectorID: d.ConnectorID, SessionID: d.SessionID, ProcessGeneration: d.ProcessGeneration, Generation: d.ConfigGeneration}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if entry := r.byKey[carrierRouteIdentityKey(identity)]; !r.closed && entry != nil {
		return entry.server
	}
	return nil
}

// replace swaps the channel in use; the old one stays a moment for replies on their way, unless the route ends.
func (r *udpRoute) replace(next *udpLive) {
	old := r.live.Swap(next)
	if old == nil {
		return
	}
	end := func() {
		_ = old.channel.Close()
		old.lease.Release()
	}
	if next == nil {
		end()
	}
	r.report(old)
	if next == nil {
		return
	}
	time.AfterFunc(udpOverlap, end)
}

// watch returns when the route needs another channel, and how long to wait before it asks for one.
func (r *udpRoute) watch(ctx context.Context, live *udpLive) time.Duration {
	ticker := time.NewTicker(udpWatch)
	defer ticker.Stop()
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return 0
		case <-live.channel.Done():
			r.replace(nil)
			return 0
		case <-ticker.C:
		}
		r.report(live)
		r.flows.Expire(time.Now())
		check, cancel := context.WithTimeout(ctx, udpWatch)
		refreshed, err := r.owner.cfg.Authority.ResolveDecision(check, live.decision)
		cancel()
		switch {
		case err == nil && live.decision.Revalidate(refreshed, live.open, live.decision.EdgeNodeID, live.decision.EdgeProcessEpoch, time.Now().UTC()) == nil:
			failures = 0
		case err == nil || errors.Is(err, connectorprotocol.ErrIngressDenied):
			// Paused, revoked, or now under another decision: nothing passes on this one.
			r.replace(nil)
			return 100 * time.Millisecond
		default: // control is unavailable: what runs keeps running, as an open TCP stream does
			failures++
		}
		// The machine has another carrier (it reconnected, or got UDP through where only TCP did).
		next := r.owner.currentDecision(ctx, live.decision)
		if server := r.owner.cfg.Routes.serverFor(next); failures == 0 && server != nil && server != live.server {
			r.held = next
			return 0
		}
	}
}

// report hands the bytes since the last report to the usage meter and tells the owner about refused packets.
func (r *udpRoute) report(live *udpLive) {
	b := live.decision.Binding
	if usage := live.lease.usage; usage != nil {
		in, out := r.in.Swap(0), r.out.Swap(0)
		if in+out > 0 {
			err := usage.Record(b.EnvironmentID, b.RouteID, b.RouteGeneration, in, out, ingressUsageAuthority(live.decision))
			if err != nil {
				r.in.Add(in)
				r.out.Add(out)
			}
			r.stuck.Store(err != nil)
		}
	}
	var refused uint64
	for v := range udpflow.Verdicts {
		if v != udpflow.DropNoFlow { // a reply after its client left is nobody's limit
			refused += r.drops[v].Load()
		}
	}
	if refused+r.slowed.Load() == 0 || time.Since(r.logged) < 10*time.Second {
		return
	}
	r.logged = time.Now()
	attributes := []any{"route_id", b.RouteID, "public_port", b.PublicPort, "bandwidth", r.slowed.Swap(0)}
	for v := udpflow.Pass + 1; v < udpflow.Verdicts; v++ {
		attributes = append(attributes, v.String(), r.drops[v].Swap(0))
	}
	slog.Info("public_udp_packets_refused", attributes...)
	edgetelemetry.NoteRefusals(b.Hostname, refused)
}
