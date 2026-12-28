package edgehttp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/forward"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	edgetelemetry "github.com/pinksaucepasta/paperboat/edge/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/shared/addrlimit"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	"github.com/pinksaucepasta/paperboat/shared/safego"

	"github.com/pinksaucepasta/paperboat/edge/internal/handover"
	"github.com/pinksaucepasta/paperboat/edge/internal/maintenance"
)

type PublicTCPAuthority interface {
	Snapshot(context.Context) ([]connectorprotocol.IngressDecision, error)
	SnapshotForHost(context.Context, string) ([]connectorprotocol.IngressDecision, error)
	ResolveDecision(context.Context, connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error)
}

type PublicTCPListenerConfig struct {
	OnFailure func(context.Context, string, error)
	// RouteGrace is how long a TLS name that is not admitted yet waits to be (after a handover takeover); nil or 0 waits not.
	RouteGrace func() time.Duration
	// HoldableName says whether a name can be ours (under the edge's temporary tunnel, tunnel or runtime domain); only such
	// names, and names the authority snapshot knows, wait for the grace. Nil holds none.
	HoldableName func(string) bool
	// Moved says whether a name's carrier here only finishes what it serves, its machine having moved to other edges.
	Moved func(string) bool
	// Entries are this edge's regions (one, or one of each workspace a customer's edge serves), as the control plane last said: it listens
	// on the ports of the tunnels that come in there. A tunnel of another region is served here only to visitors that region's edges
	// forward. Nil listens for every region.
	Entries func() []string
	// UnknownNameTLS answers names with no live decision with the branded not-found page (wildcard fallback).
	UnknownNameTLS         *tls.Config
	ListenHost             string
	InfrastructureHostname string
	// CarrierTunnelHostname is this node's HTTPS carrier tunnel name (shared/carriertunnel): always served here,
	// never by a route's authority or a peer.
	CarrierTunnelHostname string
	// Local is the rule for the names of a server on this machine; nil without one.
	Local *LocalHTTPS
	// Relay carries a connection that asks for this node's relay (nodemesh.RelayWSSALPN) to it until it ends; nil: none here.
	Relay     func(context.Context, net.Conn)
	Authority PublicTCPAuthority
	Routes    *DataCarrierRouteRegistry
	Interval  time.Duration
	Listen    func(string, string) (net.Listener, error)
	// Maintenance, while on, closes every public port, and every name on 443 gets the maintenance page.
	Maintenance *maintenance.State
	// StateDir keeps what a replacing process needs of the UDP ports (empty: nothing is kept).
	StateDir string
}

// PublicTCPListeners owns only sockets authorized by the server's complete
// edge-process snapshot. Numeric ports are never allocated here.
type PublicTCPListeners struct {
	cfg        PublicTCPListenerConfig
	mu         sync.Mutex
	streams    sync.WaitGroup
	ctx        context.Context
	cancel     context.CancelFunc
	done       chan struct{}
	listeners  map[string]*publicTCPListener
	sharedTLS  *SharedTLSListener
	browser    *BrowserAccess
	forwarding *ForwardHooks
	// forward carries one accepted connection; tests replace it.
	forward func(context.Context, net.Conn, connectorprotocol.IngressDecision, func(context.Context, connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error)) error
	// sources bounds one visitor address's open connections. A publication is never capped: how many visitors a
	// user's service serves is theirs to decide; resource alerts watch node capacity.
	sources *addrlimit.Limiter
	udp     *publicUDP
	wake    chan struct{}
}

// SetForwarding makes the shared TLS listener forward to other nodes (and take their forwarded visitors). It may be
// called before or after WrapTLSListener.
func (p *PublicTCPListeners) SetForwarding(hooks ForwardHooks) {
	p.mu.Lock()
	p.forwarding = &hooks
	shared := p.sharedTLS
	p.mu.Unlock()
	if shared != nil {
		shared.SetForwarding(hooks)
	}
}

// Inject hands a visitor another node forwarded to the shared TLS listener (SharedTLSListener.Inject); before the
// listener exists the node cannot serve it, which a forwarder reads as draining.
func (p *PublicTCPListeners) Inject(conn net.Conn, visitor net.Addr) error {
	p.mu.Lock()
	shared := p.sharedTLS
	p.mu.Unlock()
	if shared == nil {
		return forward.ErrDraining
	}
	return shared.Inject(conn, visitor)
}

// SetBrowserAccess makes the unknown-name page of listeners wrapped afterwards the one the HTTP handler answers
// (nil keeps the plain not-found page). Call it before WrapTLSListener.
func (p *PublicTCPListeners) SetBrowserAccess(b *BrowserAccess) {
	p.mu.Lock()
	p.browser = b
	p.mu.Unlock()
}

type publicTCPListener struct {
	listener      net.Listener
	decision      connectorprotocol.IngressDecision
	cancel        context.CancelFunc
	done          chan struct{}
	preparedUntil time.Time
	// forward has a port when this node listens on it only to forward its visitors to the node holding the tunnel (the
	// peer directory names the port); a local decision for the port takes the socket over.
	forward nodemesh.EntryPort
}

// entry reports whether this edge listens on the public ports of tunnels that come in on region.
func (p *PublicTCPListeners) entry(region string) bool {
	return p.cfg.Entries == nil || slices.Contains(p.cfg.Entries(), region)
}

// forwardBindBatch bounds the directory ports bound in one reconcile tick: a node that learns 50,000 ports at
// once (a cold start, a seed refresh) must not stall the loop (and every other tunnel's accept) binding them all in
// one pass; the rest follow on the next ticks.
const forwardBindBatch = 2000

func NewPublicTCPListeners(cfg PublicTCPListenerConfig) (*PublicTCPListeners, error) {
	if cfg.Authority == nil || cfg.Routes == nil || net.ParseIP(cfg.ListenHost) == nil {
		return nil, errors.New("public TCP listener configuration is invalid")
	}
	if cfg.Interval == 0 {
		cfg.Interval = 2 * time.Second
	}
	if cfg.Interval < 100*time.Millisecond {
		return nil, errors.New("public TCP listener bounds are invalid")
	}
	if cfg.Listen == nil {
		cfg.Listen = handover.Listen
	}
	p := &PublicTCPListeners{cfg: cfg, listeners: make(map[string]*publicTCPListener), forward: cfg.Routes.ForwardPublicTCP,
		sources: addrlimit.NewInFlight(addrlimit.Streams), wake: make(chan struct{}, 1)}
	p.udp = newPublicUDP(p)
	return p, nil
}

// PrepareTCPRoutes binds every reserved socket before the route worker reports
// the assignment ready. The authority snapshot subsequently supplies the
// exact forwarding decision; connections arriving before that are denied.
func (p *PublicTCPListeners) PrepareTCPRoutes(ctx context.Context, rules []route.RouteRule) error {
	if p == nil || ctx == nil {
		return errors.New("public TCP listeners are unavailable")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ctx == nil || p.ctx.Err() != nil {
		return errors.New("public listeners are not running")
	}
	if p.cfg.Maintenance.On() {
		return nil // reconcile binds them afterwards
	}
	for _, rule := range rules {
		if rule.Kind == route.TunnelTLS {
			if rule.PublicTCPPort != 443 || rule.PublicTCPListenerID != "listener_tls_443" || p.sharedTLS == nil || p.sharedTLS.ctx.Err() != nil {
				return errors.New("TLS routing requires the ready shared HTTPS listener on TCP 443")
			}
			continue
		}
		if !p.entry(rule.Entry) {
			continue // its visitors come in on other edges
		}
		if rule.Kind == route.TunnelUDP {
			if err := p.udp.prepare(rule); err != nil {
				return err
			}
			continue
		}
		if rule.Kind != route.TunnelTCP || rule.PublicTCPListenerID == "" || rule.PublicTCPPort == 0 {
			return errors.New("public TCP listener assignment is invalid")
		}
		if !edgeports.PublicTCP(int(rule.PublicTCPPort)) {
			return fmt.Errorf("public TCP port %d is outside the allowed range %d-%d", rule.PublicTCPPort, edgeports.PublicTCPMin, edgeports.PublicTCPMax)
		}
		if live := p.listeners[rule.PublicTCPListenerID]; live != nil {
			if live.decision.Binding.PublicPort != rule.PublicTCPPort || live.decision.Binding.Protocol != rule.Protocol && rule.Protocol != "" {
				return errors.New("public TCP listener identity changed port")
			}
			live.preparedUntil = time.Now().Add(2 * p.cfg.Interval)
			continue
		}
		listener, err := p.cfg.Listen("tcp", net.JoinHostPort(p.cfg.ListenHost, strconv.Itoa(int(rule.PublicTCPPort))))
		if err != nil {
			return fmt.Errorf("bind public TCP port %d: %w", rule.PublicTCPPort, err)
		}
		listenerCtx, cancel := context.WithCancel(p.ctx)
		protocol := "tcp"
		decision := connectorprotocol.IngressDecision{Binding: connectorprotocol.IngressBinding{ListenerID: rule.PublicTCPListenerID, PublicPort: rule.PublicTCPPort, Entry: rule.Entry, Protocol: protocol, Audience: "public"}}
		live := &publicTCPListener{listener: listener, decision: decision, cancel: cancel, done: make(chan struct{}), preparedUntil: time.Now().Add(2 * p.cfg.Interval)}
		p.listeners[rule.PublicTCPListenerID] = live
		p.streams.Add(1)
		go p.accept(listenerCtx, live)
	}
	return nil
}

func (p *PublicTCPListeners) Start(ctx context.Context) error {
	if p == nil || ctx == nil {
		return errors.New("public TCP listeners are unavailable")
	}
	p.mu.Lock()
	if p.cancel != nil {
		p.mu.Unlock()
		return errors.New("public TCP listeners already started")
	}
	p.ctx, p.cancel = context.WithCancel(context.WithoutCancel(ctx))
	p.done = make(chan struct{})
	done := p.done
	p.mu.Unlock()
	p.observe(ctx, "public_tcp_reconcile", p.reconcile(ctx))
	go p.run(done)
	p.streams.Add(1)
	go func() {
		defer safego.Report()
		defer p.streams.Done()
		p.udp.run(p.ctx)
	}()
	return nil
}

// Wake reconciles the ports at once: a route was just activated, and its first visitors must not wait for the next tick.
func (p *PublicTCPListeners) Wake() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *PublicTCPListeners) run(done chan struct{}) {
	defer safego.Report()
	defer close(done)
	ticker := time.NewTicker(p.cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-ticker.C:
		case <-p.wake:
		}
		ctx, cancel := context.WithTimeout(p.ctx, p.cfg.Interval)
		p.observe(ctx, "public_tcp_reconcile", p.reconcile(ctx))
		cancel()
	}
}

func (p *PublicTCPListeners) reconcile(ctx context.Context) error {
	if p.cfg.Maintenance.On() {
		p.withdrawAll()
		p.udp.dropAll()
		return nil
	}
	decisions, err := p.cfg.Authority.Snapshot(ctx)
	if err != nil {
		p.withdrawDecisionListeners()
		return err
	}
	udpErr := p.udp.reconcile(ctx, decisions, p.forwardedUDPPorts())
	sort.Slice(decisions, func(i, j int) bool { return decisions[i].Binding.ListenerID < decisions[j].Binding.ListenerID })
	desired := make(map[string]connectorprotocol.IngressDecision)
	ports := make(map[uint16]string)
	conflicting := make(map[string]bool) // listeners that share a port, or have two
	for _, d := range decisions {
		if d.Binding.Protocol != "tcp" || d.Binding.Audience != "public" || d.Validate(time.Now().UTC()) != nil || !p.entry(d.Binding.Entry) {
			continue
		}
		if !edgeports.PublicTCP(int(d.Binding.PublicPort)) {
			if p.cfg.OnFailure != nil {
				p.cfg.OnFailure(ctx, "public_tcp_port_range", fmt.Errorf("public TCP port %d is outside the allowed range", d.Binding.PublicPort))
			}
			continue
		}
		id := d.Binding.ListenerID
		if holder, ok := ports[d.Binding.PublicPort]; ok && holder != id {
			conflicting[holder], conflicting[id] = true, true
			continue
		}
		ports[d.Binding.PublicPort] = id
		current, ok := desired[id]
		if ok && current.Binding.PublicPort != d.Binding.PublicPort {
			conflicting[id] = true
			continue
		}
		if !ok || d.AssignmentGeneration > current.AssignmentGeneration {
			desired[id] = d
		}
	}
	failures := []error{udpErr}
	if len(conflicting) != 0 {
		// Which of them is right cannot be told, so none of them gets a port. The others keep theirs.
		maps.DeleteFunc(desired, func(id string, _ connectorprotocol.IngressDecision) bool { return conflicting[id] })
		maps.DeleteFunc(ports, func(_ uint16, id string) bool { return conflicting[id] })
		ids := slices.Sorted(maps.Keys(conflicting))
		failures = append(failures, fmt.Errorf("conflicting public TCP listener authority: %d listeners: %s", len(ids), strings.Join(ids[:min(len(ids), 8)], ", ")))
	}
	wanted := p.forwardedPorts(ports)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.adoptForwardListeners(desired, ports, wanted)
	for id, live := range p.listeners {
		if live.forward.Port != 0 {
			continue
		}
		next, ok := desired[id]
		if !ok && time.Now().Before(live.preparedUntil) {
			continue
		}
		if !ok || next.Binding.PublicPort != live.decision.Binding.PublicPort || next.Binding.Protocol != live.decision.Binding.Protocol {
			live.cancel()
			_ = live.listener.Close()
			delete(p.listeners, id)
			continue
		}
		live.decision = next
		live.preparedUntil = time.Time{}
		delete(desired, id)
	}
	for id, decision := range desired {
		listener, listenErr := p.cfg.Listen("tcp", net.JoinHostPort(p.cfg.ListenHost, strconv.Itoa(int(decision.Binding.PublicPort))))
		if listenErr != nil {
			failures = append(failures, fmt.Errorf("bind public TCP port %d: %w", decision.Binding.PublicPort, listenErr))
			continue
		}
		listenerCtx, cancel := context.WithCancel(p.ctx)
		live := &publicTCPListener{listener: listener, decision: decision, cancel: cancel, done: make(chan struct{})}
		p.listeners[id] = live
		p.streams.Add(1)
		go p.accept(listenerCtx, live)
	}
	return errors.Join(append(failures, p.bindForwardPorts(wanted))...)
}

// forwardedPorts are the public ports to listen on only to forward: the ones of this edge's region that the peer directory
// has a holder for and no local decision covers.
func (p *PublicTCPListeners) forwardedPorts(local map[uint16]string) []nodemesh.EntryPort {
	p.mu.Lock()
	hooks := p.forwarding
	p.mu.Unlock()
	if hooks == nil {
		return nil
	}
	directory, ok := hooks.Forwarder.(interface{ TCPPorts() []nodemesh.EntryPort })
	if !ok {
		return nil
	}
	var wanted []nodemesh.EntryPort
	for _, port := range directory.TCPPorts() {
		if _, covered := local[port.Port]; !covered && edgeports.PublicTCP(int(port.Port)) && p.entry(port.Entry) {
			wanted = append(wanted, port)
		}
	}
	return wanted
}

// adoptForwardListeners settles the sockets that only forward: a port a local decision now covers keeps its socket
// under the decision (a local decision wins, the accept path becomes the holder's), a port no longer wanted closes,
// and a wanted port that is already bound leaves wanted. Caller holds p.mu.
func (p *PublicTCPListeners) adoptForwardListeners(desired map[string]connectorprotocol.IngressDecision, local map[uint16]string, wanted []nodemesh.EntryPort) {
	keep := make(map[nodemesh.EntryPort]bool, len(wanted))
	for _, port := range wanted {
		keep[port] = true
	}
	for id, live := range p.listeners {
		if live.forward.Port == 0 {
			continue
		}
		if listenerID, covered := local[live.forward.Port]; covered {
			if _, bound := p.listeners[listenerID]; !bound {
				delete(p.listeners, id)
				live.forward, live.decision = nodemesh.EntryPort{}, desired[listenerID]
				p.listeners[listenerID] = live // the reconcile below adopts the decision like any bound listener's
				continue
			}
		} else if keep[live.forward] {
			continue
		}
		live.cancel()
		_ = live.listener.Close()
		delete(p.listeners, id)
	}
}

// bindForwardPorts binds the wanted ports that are not bound yet, at most forwardBindBatch per call. A port another
// process holds is skipped, not fatal: the first such error is returned after the rest were tried. Caller holds p.mu.
func (p *PublicTCPListeners) bindForwardPorts(wanted []nodemesh.EntryPort) error {
	bound := make(map[uint16]bool, len(p.listeners))
	for _, live := range p.listeners {
		if live.forward.Port != 0 {
			bound[live.forward.Port] = true
		} else {
			bound[live.decision.Binding.PublicPort] = true
		}
	}
	var first error
	batch := 0
	for _, port := range wanted {
		if bound[port.Port] {
			continue
		}
		if batch == forwardBindBatch {
			break
		}
		batch++
		listener, err := p.cfg.Listen("tcp", net.JoinHostPort(p.cfg.ListenHost, strconv.Itoa(int(port.Port))))
		if err != nil {
			if first == nil {
				first = fmt.Errorf("bind forwarded public TCP port %d: %w", port.Port, err)
			}
			continue
		}
		listenerCtx, cancel := context.WithCancel(p.ctx)
		live := &publicTCPListener{listener: listener, cancel: cancel, done: make(chan struct{}), forward: port}
		p.listeners[nodemesh.TCPKey(port)] = live
		bound[port.Port] = true
		p.streams.Add(1)
		go p.accept(listenerCtx, live)
	}
	return first
}

func (p *PublicTCPListeners) accept(ctx context.Context, live *publicTCPListener) {
	defer safego.Report()
	defer p.streams.Done()
	defer close(live.done)
	for {
		connection, err := live.listener.Accept()
		if err != nil {
			p.mu.Lock()
			for id, current := range p.listeners {
				if current == live {
					delete(p.listeners, id)
					break
				}
			}
			p.mu.Unlock()
			failureCtx := ctx
			if ctx.Err() == nil {
				failureCtx = context.WithoutCancel(ctx)
			}
			live.cancel()
			_ = live.listener.Close()
			p.observe(failureCtx, "public_tcp_listener", err)
			return
		}
		p.mu.Lock()
		decision, forwardPort, hooks := live.decision, live.forward, p.forwarding
		p.mu.Unlock()
		releaseSource, ok := p.admit(connection)
		if !ok {
			_ = connection.Close()
			p.observe(ctx, "public_tcp_stream", errPublicTCPOverShare)
			edgetelemetry.NoteRefusal(decision.Binding.Hostname)
			continue
		}
		p.streams.Add(1)
		go func() {
			defer safego.Report()
			defer p.streams.Done()
			defer releaseSource()
			if forwardPort.Port != 0 {
				p.forwardTCP(ctx, connection, forwardPort, hooks)
				return
			}
			current := p.currentDecision(ctx, decision)
			// The machine moved: a new visitor goes to the edge it is on now, or stays here when that one does not take them.
			if key := nodemesh.TCPKey(nodemesh.EntryPort{Entry: current.Binding.Entry, Port: current.Binding.PublicPort}); hooks != nil && hooks.Forwarder != nil && p.cfg.Routes.serverFor(current).Moved() && len(hooks.Forwarder.Holders(key)) != 0 {
				keepPublicTCPAlive(connection)
				if hooks.Forwarder.Forward(ctx, connection, key) == nil {
					_ = connection.Close()
					return
				}
			}
			p.observe(ctx, "public_tcp_stream", p.forward(ctx, connection, current, p.cfg.Authority.ResolveDecision))
		}()
	}
}

// currentDecision is what the authority holds now for the listener whose reconciled copy is held. The listener takes its
// copy at each reconcile (every control interval), so by the time a visitor arrives it can have expired
// (IngressAuthorityLifetime from issue) or name a connector session, policy or configuration that has since changed.
// Only a valid decision of the present snapshot for the same account, tunnel, listener and port is taken: one whose
// carrier is attached here first (a newer assignment whose carrier has not arrived would refuse a visitor the attached
// one serves), then the newest assignment, as reconcile picks it; between equals, the one on held's session. With none
// (revoked, lapsed or moved) held is returned, and ForwardPublicTCP refuses it against the same authority. Only held's hostname is looked
// up, in memory: this runs for every connection, also one the owner's IP lists then refuse.
func (p *PublicTCPListeners) currentDecision(ctx context.Context, held connectorprotocol.IngressDecision) connectorprotocol.IngressDecision {
	decisions, err := p.cfg.Authority.SnapshotForHost(ctx, held.Binding.Hostname)
	if err != nil {
		return held
	}
	best, found, attached := held, false, false
	now := time.Now().UTC()
	sameSession := func(d connectorprotocol.IngressDecision) bool {
		return d.ConnectorID == held.ConnectorID && d.SessionID == held.SessionID
	}
	for _, d := range decisions {
		b, h := d.Binding, held.Binding
		if b.Protocol != h.Protocol || b.Audience != h.Audience || b.ListenerID != h.ListenerID || b.PublicPort != h.PublicPort || b.AccountID != h.AccountID || b.TunnelID != h.TunnelID || d.Validate(now) != nil {
			continue
		}
		here := p.cfg.Routes.carrierFor(d)
		better := d.AssignmentGeneration > best.AssignmentGeneration || d.AssignmentGeneration == best.AssignmentGeneration && sameSession(d) && !sameSession(best)
		if !found || here && !attached || here == attached && better {
			best, found, attached = d, true, here
		}
	}
	return best
}

var errPublicTCPOverShare = errors.New("public TCP connection refused: its visitor address holds its full share of connections")

// admit takes one connection from the visitor address's share.
func (p *PublicTCPListeners) admit(connection net.Conn) (release func(), ok bool) {
	address, _, err := net.SplitHostPort(connection.RemoteAddr().String())
	if err != nil {
		address = connection.RemoteAddr().String()
	}
	return p.sources.Admit(address, false)
}

func (p *PublicTCPListeners) observe(ctx context.Context, phase string, err error) {
	if err == nil || p.cfg.OnFailure == nil {
		return
	}
	if requestErrorLeaves(err, func(leaf error) bool {
		return leaf == context.Canceled || leaf == io.EOF || ctxErr(ctx) == context.Canceled && (leaf == net.ErrClosed || leaf == io.ErrClosedPipe)
	}, true) {
		return
	}
	// A sole control failure was already published at the authenticated HTTP boundary.
	current := err
	for depth := 0; current != nil && depth < 8; depth++ {
		if attempt, ok := current.(*control.RequestFailure); ok && attempt != nil {
			return
		}
		wrapped, ok := current.(interface{ Unwrap() error })
		if !ok {
			break
		}
		current = wrapped.Unwrap()
	}
	p.cfg.OnFailure(ctx, phase, err)
}

// withdrawDecisionListeners closes the listeners a local decision owns. The ones that only forward stay: they depend
// on the peer directory, not on this node's authority, and a control outage must not cut their visitors.
func (p *PublicTCPListeners) withdrawDecisionListeners() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, live := range p.listeners {
		if live.forward.Port == 0 {
			live.cancel()
			_ = live.listener.Close()
			delete(p.listeners, id)
		}
	}
}

func (p *PublicTCPListeners) withdrawAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, live := range p.listeners {
		live.cancel()
		_ = live.listener.Close()
		delete(p.listeners, id)
	}
}

// Drain lets the open connections to a server on this machine finish until ctx ends; the listener closes meanwhile.
func (p *PublicTCPListeners) Drain(ctx context.Context) {
	p.mu.Lock()
	shared := p.sharedTLS
	p.mu.Unlock()
	if shared != nil {
		p.cfg.Local.drain(ctx, shared.done)
	}
}

func (p *PublicTCPListeners) Shutdown(ctx context.Context) error {
	if p == nil || ctx == nil {
		return nil
	}
	p.cfg.Local.stop()
	p.mu.Lock()
	cancel, done := p.cancel, p.done
	p.cancel = nil
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	p.withdrawAll()
	p.udp.save()
	p.udp.dropAll()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	stopped := make(chan struct{})
	go func() { p.streams.Wait(); close(stopped) }()
	select {
	case <-stopped:
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// ServesHTTPS reports whether this node answers host over HTTPS itself, by the shared TLS listener's own decision (false
// until the listener exists): the gate that keeps HTTP/3, which is never forwarded, to names held here.
func (p *PublicTCPListeners) ServesHTTPS(host string) bool {
	p.mu.Lock()
	shared := p.sharedTLS
	p.mu.Unlock()
	return shared != nil && shared.ServesHTTPS(host)
}

// WrapTLSListener transfers dispatch ownership to the HTTPS server's listener.
// PublicTCPListeners only checks readiness; it never binds or closes TCP443.
func (p *PublicTCPListeners) WrapTLSListener(listener net.Listener, httpsHostname func(string) bool, admittedHTTPSHostname func(string) bool) (net.Listener, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sharedTLS != nil {
		return nil, errors.New("shared TLS listener already configured")
	}
	if listener == nil || httpsHostname == nil || p.cfg.InfrastructureHostname != "" && !validSNIHostname(p.cfg.InfrastructureHostname) && net.ParseIP(p.cfg.InfrastructureHostname) == nil {
		return nil, errors.New("shared TLS listener configuration is invalid")
	}
	shared := prepareSharedTLSListener(listener, p.cfg.Authority, p.cfg.Routes, httpsHostname, p.cfg.InfrastructureHostname, admittedHTTPSHostname, func(_ context.Context, phase string, cause error) {
		p.mu.Lock()
		ctx := p.ctx
		p.mu.Unlock()
		if ctx == nil {
			ctx = context.Background()
		}
		p.observe(ctx, phase, cause)
	})
	shared.ServeUnknownNamesWithPage(p.cfg.UnknownNameTLS)
	shared.browser = p.browser
	shared.routeGrace = p.cfg.RouteGrace
	shared.holdableName = p.cfg.HoldableName
	shared.moved = p.cfg.Moved
	shared.maintenance = p.cfg.Maintenance
	shared.carrierTunnelHostname = p.cfg.CarrierTunnelHostname
	shared.local = p.cfg.Local
	shared.relay = p.cfg.Relay
	if p.forwarding != nil {
		shared.SetForwarding(*p.forwarding)
	}
	p.sharedTLS = shared
	go shared.run()
	return shared, nil
}

// AdmitHTTP3 is the HTTP/3 server's name gate (SharedTLSListener.AdmitHTTP3); false until the listener exists.
func (p *PublicTCPListeners) AdmitHTTP3(host string) bool {
	p.mu.Lock()
	shared := p.sharedTLS
	p.mu.Unlock()
	return shared != nil && shared.AdmitHTTP3(host)
}
