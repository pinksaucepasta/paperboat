package edgehttp

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/maintenance"
	"github.com/pinksaucepasta/paperboat/shared/addrlimit"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"golang.org/x/time/rate"
)

// SharedTLSListener dispatches the original ClientHello before any TLS writes.
// HTTPS connections are handed to net/http's existing ServeTLS implementation;
// opaque streams remain owned here through forwarding and shutdown.
type SharedTLSListener struct {
	net.Listener
	authority              PublicTCPAuthority
	routes                 *DataCarrierRouteRegistry
	httpsHostname          func(string) bool
	admittedHTTPSHostname  func(string) bool
	previewHTTPSAuthority  func(context.Context, string) error
	infrastructureHostname string
	carrierTunnelHostname  string                          // WrapTLSListener
	relay                  func(context.Context, net.Conn) // PublicTCPListenerConfig.Relay
	maintenance            *maintenance.State              // PublicTCPListenerConfig.Maintenance
	local                  *LocalHTTPS                     // the names of a server on this machine, PublicTCPListenerConfig.Local
	ctx                    context.Context
	cancel                 context.CancelFunc
	// hello bounds reading a ClientHello; Close ends it at once, so a client that sent nothing is not waited for.
	hello       context.Context
	cancelHello context.CancelFunc
	ready       chan net.Conn
	// hooks are the node-forwarding hooks, nil on a node that does not forward (SetForwarding).
	hooks atomic.Pointer[ForwardHooks]
	// forward carries one passthrough stream (the route registry's ForwardPublicTCP).
	forward func(context.Context, net.Conn, connectorprotocol.IngressDecision, func(context.Context, connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error)) error
	done    chan struct{}
	workers sync.WaitGroup
	// dispatching counts connections accepted and not yet handed to the HTTP server or refused.
	dispatching sync.WaitGroup
	closeOnce   sync.Once
	mu          sync.Mutex
	acceptErr   error
	onFailure   func(context.Context, string, error)
	closeErr    error
	// unknown completes TLS for a name with no live decision (a stopped or unknown preview) and answers
	// only the branded "does not exist" page; it never reaches the HTTPS handler or an origin.
	unknown *tls.Config
	// browser, when set, makes the unknown-name page the same one the HTTP handler answers (see serveNotFoundPage).
	browser *BrowserAccess
	// routeGrace and held: right after a handover takeover a name whose host has not re-attached its carrier
	// yet is held until it is admitted or the grace ends, instead of answering the not-found page at once (the test host
	// 2026-11-09: 404s up to 6 s after every edge swap). Only a name that can be ours is held (holdableName: under
	// our preview, tunnel or runtime domain; or one the authority snapshot names), and held bounds how many.
	routeGrace   func() time.Duration
	holdableName func(string) bool
	moved        func(string) bool // PublicTCPListenerConfig.Moved
	held         *holdSet
	http3Held    *holdSet
	// handshakes is the per-address TLS handshake rate. A name has no connection limit: floods are bounded per
	// client address (edge abuse plan, L2; Tailscale's derper limits each client, not the server).
	handshakes *addrlimit.Limiter
	// closedLog bounds the edge_tls_visitor_closed lines: anyone can open connections that end there.
	closedLog *rate.Limiter
}

// holdSet bounds the connections held during a takeover grace: overall, per name, and with a reserve of slots only
// names the authority snapshot knows may use, so random names under our domains cannot starve a real preview.
type holdSet struct {
	mu                       sync.Mutex
	total, max, perName, rsv int
	names                    map[string]int
}

func newHoldSet(max, perName, reserve int) *holdSet {
	return &holdSet{max: max, perName: perName, rsv: reserve, names: make(map[string]int)}
}

// acquire takes one hold on name, or reports false when a bound is reached; release gives it back.
func (h *holdSet) acquire(name string, known bool) (release func(), ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	limit := h.max
	if !known {
		limit -= h.rsv
	}
	if h.total >= limit || h.names[name] >= h.perName {
		return nil, false
	}
	h.total++
	h.names[name]++
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.total--
		if h.names[name]--; h.names[name] == 0 {
			delete(h.names, name)
		}
	}, true
}

// carrierAuthorityWait bounds the wait for the server to confirm a name whose carrier is attached here after
// its first lookup timed out or did not list it yet.
const carrierAuthorityWait = 10 * time.Second

// takeoverHoldMax, takeoverHoldPerName and takeoverHoldReserve size the TLS holds: 256 at once, at most 16 per
// name, the last 64 for names the authority knows.
const (
	takeoverHoldMax     = 256
	takeoverHoldPerName = 16
	takeoverHoldReserve = 64
	http3HoldMax        = 64 // HTTP/3 handshakes waiting for a carrier (AdmitHTTP3)
)

var errHandshakeRate = errors.New("client address over its TLS handshake rate")

// ServeUnknownNamesWithPage sets the TLS config (the edge certificate selector, wildcard fallback) used to
// answer names that have no live decision with the branded not-found page instead of dropping TLS.
func (l *SharedTLSListener) ServeUnknownNamesWithPage(config *tls.Config) {
	if config != nil {
		config = config.Clone()
		config.NextProtos = []string{"http/1.1"}
	}
	l.unknown = config
}

// prepareSharedTLSListener makes the listener; it takes connections once run starts, so every other field is set before that.
func prepareSharedTLSListener(listener net.Listener, authority PublicTCPAuthority, routes *DataCarrierRouteRegistry, httpsHostname func(string) bool, infrastructureHostname string, admittedHTTPSHostname func(string) bool, previewHTTPSAuthority func(context.Context, string) error, observe func(context.Context, string, error)) *SharedTLSListener {
	ctx, cancel := context.WithCancel(context.Background())
	l := &SharedTLSListener{Listener: listener, authority: authority, routes: routes, httpsHostname: httpsHostname, admittedHTTPSHostname: admittedHTTPSHostname, previewHTTPSAuthority: previewHTTPSAuthority, infrastructureHostname: infrastructureHostname, ctx: ctx, cancel: cancel, ready: make(chan net.Conn), held: newHoldSet(takeoverHoldMax, takeoverHoldPerName, takeoverHoldReserve), http3Held: newHoldSet(http3HoldMax, takeoverHoldPerName, 0), forward: routes.ForwardPublicTCP, done: make(chan struct{}), onFailure: observe,
		handshakes: addrlimit.New(addressHandshakeRate, addrlimit.Rate{}, 0),
		closedLog:  rate.NewLimiter(1, 10)}
	l.hello, l.cancelHello = context.WithCancel(ctx)
	return l
}

func (l *SharedTLSListener) run() {
	defer safego.Report()
	defer close(l.done)
	defer l.stop()
	defer l.workers.Wait()
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			l.mu.Lock()
			l.acceptErr = err
			l.mu.Unlock()
			l.finishDispatches()
			l.stop()
			return
		}
		if host, _, err := net.SplitHostPort(conn.RemoteAddr().String()); err == nil {
			if _, ok := l.handshakes.Admit(host, false); !ok {
				_ = conn.Close()
				l.logClosed("handshake_rate", "")
				l.observe("tls_handshake_rate", errHandshakeRate)
				continue
			}
		}
		l.workers.Add(1)
		l.dispatching.Add(1)
		l.startDispatch(conn, false, true)
	}
}

// startDispatch runs dispatch for a connection whose worker (and, when counted, dispatching) count is added.
func (l *SharedTLSListener) startDispatch(conn net.Conn, forwarded, counted bool) {
	go func() {
		defer safego.Report()
		defer l.workers.Done()
		if counted {
			defer l.dispatching.Done()
		}
		l.dispatch(conn, forwarded)
	}()
}

// stop ends the listener's context. Inject checks the context and adds its worker under the same lock, so no worker
// is added once the final wait has begun.
func (l *SharedTLSListener) stop() {
	l.mu.Lock()
	l.cancel()
	l.mu.Unlock()
}

// dispatch routes one accepted connection. forwarded marks a visitor another node passed on (Inject): it is served
// here or answered not-found, never forwarded again (hop limit 1).
func (l *SharedTLSListener) dispatch(conn net.Conn, forwarded bool) {
	owned := true
	defer func() {
		if owned {
			_ = conn.Close()
		}
	}()
	hooks := l.hooks.Load()
	var protocols []string
	if !forwarded && hooks != nil && hooks.Mesh != nil {
		protocols = append(protocols, nodemesh.EdgeForwardALPN)
	}
	if !forwarded && l.relay != nil {
		protocols = append(protocols, nodemesh.RelayWSSALPN)
	}
	replay, info, err := inspectClientHello(l.hello, conn, l.infrastructureHostname, protocols...)
	if err != nil {
		l.observe("tls_dispatch", err)
		return
	}
	if info.protocol == nodemesh.RelayWSSALPN {
		// A machine asking for this node's relay: passed on unopened, the relay authenticates it. The worker holds it.
		owned = false
		l.workers.Add(1)
		go func() {
			defer safego.Report()
			defer l.workers.Done()
			defer conn.Close()
			l.relay(l.ctx, replay)
		}()
		return
	}
	if info.protocol == nodemesh.EdgeForwardALPN {
		// A peer's node link: the mesh authenticates it by certificate pin before anything else happens.
		if hooks.Mesh.Accept(replay) == nil {
			owned = false
		}
		return
	}
	host := info.host
	if !forwarded && l.local.serves(host) {
		// Not a worker: an open connection outlives this listener, until the drain (LocalHTTPS.drain) ends.
		if !l.local.track(replay) {
			return
		}
		owned = false
		go func() {
			defer safego.Report()
			l.observe("local_https", l.local.pass(l.ctx, replay))
		}()
		return
	}
	if l.maintenance.On() {
		// Every name, also one this node knows nothing about since it restarted: the HTTP layer answers with the page.
		owned = false
		l.handOver(replay)
		return
	}
	began := time.Now()
	adm, ok := l.resolveHost(host)
	if !ok {
		l.logClosed(adm.refused, adm.routeID)
		return
	}
	decisions, https, infrastructureHTTPS, authorizedHTTPS, selected := adm.decisions, adm.https, adm.infrastructureHTTPS, adm.authorizedHTTPS, adm.selected
	// The machine moved: a new visitor goes to the edge it is on now. Until that one serves the name, this one does.
	if !forwarded && hooks != nil && hooks.Forwarder != nil && len(hooks.Forwarder.Holders(host)) != 0 &&
		(l.moved != nil && l.moved(host) || selected != nil && l.routes.serverFor(*selected).Moved()) && l.forwardVisitor(hooks, conn, replay, host, true) {
		owned = false
		return
	}
	if selected != nil {
		owned = false
		decision := *selected
		replay.(*replayTLSConn).sharedListener = true
		l.workers.Add(1)
		go func() {
			defer safego.Report()
			defer l.workers.Done()
			defer conn.Close()
			ctx, cancel := l.maintenance.Serving(l.ctx)
			defer cancel()
			l.observe("public_tcp_stream", l.forward(ctx, replay, decision, l.authority.ResolveDecision))
		}()
		return
	}
	// A name served here only by a cached decision has no carrier here: its carrier moved to a peer, which serves it.
	if (!authorizedHTTPS || adm.decisionOnly) && !infrastructureHTTPS && !https && !forwarded && l.forwardVisitor(hooks, conn, replay, host, false) {
		owned = false
		return
	}
	if !authorizedHTTPS && !infrastructureHTTPS {
		// A stopped tunnel no holder took above gets TLS for its 502 page (G-17), at once instead of a 404.
		if l.tunnelOffline(host) || l.awaitAdmission(conn, host, hostInDecisions(decisions, host), adm.awaitsAuthority()) {
			authorizedHTTPS = true
		} else {
			if l.holdableName != nil && l.holdableName(host) {
				holders := 0
				if hooks != nil && hooks.Forwarder != nil {
					holders = len(hooks.Forwarder.Holders(host))
				}
				logUnserved("tls_not_found", host, "forwarded", forwarded, "carrier_route", https, "decisions", len(decisions), "authority", adm.authority, "holders", holders, "sync_age_ms", syncAge(l.authority), "ms", time.Since(began).Milliseconds())
			}
			if l.unknown != nil {
				if !forwarded && forwarderStarting(hooks) {
					serveStartingPage(replay, l.unknown)
				} else if adm.lookupFailed() {
					serveLookupFailedPage(replay, l.unknown)
				} else {
					serveNotFoundPage(replay, l.unknown, l.browser, host)
				}
			}
			return
		}
	}
	owned = false
	l.handOver(replay)
}

// handOver gives the connection to the HTTPS server.
func (l *SharedTLSListener) handOver(conn net.Conn) {
	select {
	case l.ready <- conn:
	case <-l.ctx.Done():
		_ = conn.Close()
	}
}

// awaitAdmission waits, within the takeover grace, for host to be authorized for HTTPS: admitted by its attached
// carrier, or a public preview whose attachment the server confirms with a current ingress decision (the same two
// ways dispatch authorizes a name; the first only covers restricted routes). A name whose carrier is attached here
// and whose server lookup timed out or whose decision is not published yet (carrierHere) waits up to
// carrierAuthorityWait outside a takeover too: the lookup can outlast the 2 s dispatch bound on a far edge (12-03
// us-west-1, authority=timeout), and the server lists a new preview only after this edge reported its carrier (anvit
// 2026-12-15 04:00Z, authority=denied). Any other answer (denied without a carrier, withheld, unavailable) is final.
func (l *SharedTLSListener) awaitAdmission(conn net.Conn, host string, known, carrierHere bool) bool {
	grace := time.Duration(0)
	if l.routeGrace != nil {
		grace = l.routeGrace()
	}
	if carrierHere {
		grace = max(grace, carrierAuthorityWait)
	}
	if grace <= 0 || !known && !carrierHere && (l.holdableName == nil || !l.holdableName(host)) {
		return false
	}
	release, ok := l.held.acquire(host, known || carrierHere)
	if !ok {
		return false
	}
	defer release()
	ctx, cancel := context.WithTimeout(l.ctx, grace)
	defer cancel()
	gone, stopWatching := watchClient(conn)
	defer stopWatching()
	// A visitor who leaves ends a lookup still running, so its hold is released at once.
	go func() {
		select {
		case <-gone:
			cancel()
		case <-ctx.Done():
		}
	}()
	for !(l.admittedHTTPSHostname != nil && l.admittedHTTPSHostname(host)) {
		err := l.previewDecision(ctx, host)
		if err == nil {
			break
		}
		if carrierHere && !errors.Is(err, control.ErrPreviewPending) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
			// A final answer ends the wait: a takedown or an asleep owner is served its page over TLS, as dispatch
			// does; a denial or a withdrawn carrier is refused now, not at the bound.
			return l.withheldOrOffline(host)
		}
		select {
		case <-ctx.Done():
			return false
		case <-gone:
			return false
		case <-time.After(routeHoldPoll):
		}
	}
	return true
}

// watchClient reports on gone when the client closes the connection or sends anything while the edge holds it:
// a client waits silently for the server hello, so a read that returns is a client that left (or broke the
// protocol). stop ends the watch and restores the connection for the handshake.
func watchClient(conn net.Conn) (gone <-chan struct{}, stop func()) {
	left, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		var b [1]byte
		if _, err := conn.Read(b[:]); !errors.Is(err, os.ErrDeadlineExceeded) {
			close(left)
		}
	}()
	return left, func() {
		_ = conn.SetReadDeadline(time.Unix(1, 0))
		<-finished
		_ = conn.SetReadDeadline(time.Time{})
	}
}

// hostInDecisions reports whether the authority snapshot names host in any binding.
func hostInDecisions(decisions []connectorprotocol.IngressDecision, host string) bool {
	for _, d := range decisions {
		if d.Binding.Hostname == host {
			return true
		}
	}
	return false
}

// previewDecision is nil when the public preview's exact authority refreshes and the current snapshot holds its valid
// http decision; otherwise why not (ErrPreviewPending while the snapshot lacks it).
func (l *SharedTLSListener) previewDecision(ctx context.Context, host string) error {
	if l.previewHTTPSAuthority == nil {
		return connectorprotocol.ErrIngressDenied
	}
	if err := l.previewHTTPSAuthority(ctx, host); err != nil {
		return err
	}
	decisions, err := l.authority.SnapshotForHost(ctx, host)
	if err != nil {
		return err
	}
	for _, decision := range decisions {
		if decision.Binding.Protocol == "http" && decision.Binding.Hostname == host {
			return decision.Validate(time.Now().UTC())
		}
	}
	return control.ErrPreviewPending
}

// withheldOrOffline: host gets TLS for its takedown or "machine offline" page (resolveHost's rule).
func (l *SharedTLSListener) withheldOrOffline(host string) bool {
	if taken, ok := l.authority.(interface{ Withheld(string) bool }); ok && taken.Withheld(host) {
		return true
	}
	offline, ok := l.authority.(interface{ OwnerOffline(string) bool })
	return ok && offline.OwnerOffline(host)
}

// tunnelOffline: host is a tunnel the server lists as stopped serving (IngressAuthority.TunnelOffline).
func (l *SharedTLSListener) tunnelOffline(host string) bool {
	offline, ok := l.authority.(interface{ TunnelOffline(string) bool })
	return ok && offline.TunnelOffline(host)
}

func (l *SharedTLSListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.ready:
		return conn, nil
	case <-l.ctx.Done():
		l.mu.Lock()
		err := l.acceptErr
		l.mu.Unlock()
		if err == nil {
			err = net.ErrClosed
		}
		return nil, err
	}
}

// dispatchDrainWait bounds how long a closing listener lets accepted connections finish their dispatch.
const dispatchDrainWait = 5 * time.Second

// finishDispatches lets the connections already accepted reach the HTTP server (still accepting while a drain
// closes this listener first) before the context that bounds them is cancelled. Cancelled at once, a connection
// accepted just before an edge handover's release was closed unanswered (2026-11-12 22:28Z: a preview 000).
func (l *SharedTLSListener) finishDispatches() {
	done := make(chan struct{})
	go func() { l.dispatching.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(dispatchDrainWait):
	}
}

func (l *SharedTLSListener) Close() error {
	// Accepting stops here; run cancels the dispatch context once accepted connections finished (finishDispatches).
	l.closeOnce.Do(func() { l.cancelHello(); l.closeErr = l.Listener.Close() })
	<-l.done
	return l.closeErr
}

// logClosed records a visitor closed before any byte where no failure report says why. No address or name: only the
// reason and, when a decision named one, the route.
func (l *SharedTLSListener) logClosed(reason, routeID string) {
	if l.closedLog == nil || !l.closedLog.Allow() {
		return
	}
	slog.Warn("edge_tls_visitor_closed", "reason", reason, "route_id", routeID)
}

func (l *SharedTLSListener) observe(phase string, err error) {
	if err != nil && l.onFailure != nil {
		l.onFailure(l.ctx, phase, err)
	}
}

// serveNotFoundPage answers one connection with the branded not-found page over TLS, bounded to 10 s.
// The handshake fails for a name the fallback certificate does not cover. With browser access on, the page is the
// one a name behind sign-in gets (BrowserAccess.unknownName), so nothing on it tells the two apart. host is the
// TLS server name, never the request's Host header.
func serveNotFoundPage(conn net.Conn, config *tls.Config, browser *BrowserAccess, host string) {
	serveBrandedPage(conn, config, func(w http.ResponseWriter, r *http.Request) {
		w = namedNotFound{ResponseWriter: w, host: host}
		w.Header().Set("Connection", "close")
		if browser != nil {
			peer, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
			browser.unknownName(w, r.WithContext(control.WithClientIP(r.Context(), peer)), host)
			return
		}
		writeErrorPage(w, http.StatusNotFound, notFoundMessage)
	})
}

// lookupFailed: the server gave no answer about a name whose carrier is attached here (the control plane did not
// answer or timed out, its answer was unreadable, or the decision was still not published after the wait). Only a
// denial says the name is not served; anything else is answered as our failure, never as "does not exist", and the
// control client reports it (ControlFailure, once per streak). Prior art: cloudflared answers 503 when it has no rule
// for a request, never 404 (ingress/origin_service.go), and ngrok-go's GetHost treats only ERR_NGROK_706 as "does
// not exist", every other answer as a failure (privatedial/client.go).
func (a hostAdmission) lookupFailed() bool {
	return a.https && a.authority != "" && a.authority != "ok" && a.authority != "denied"
}

// serveLookupFailedPage answers one connection with a 503 that reloads itself, bounded like serveNotFoundPage.
func serveLookupFailedPage(conn net.Conn, config *tls.Config) {
	serveBrandedPage(conn, config, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		writeRefusal(w, r, http.StatusServiceUnavailable, "control_unavailable", "Paperboat couldn't look up this address", retryMessage, 2*time.Second)
	})
}

// namedNotFound logs the name a not-found page answered next to its support reference (the page_404 line has the
// reference only).
type namedNotFound struct {
	http.ResponseWriter
	host string
}

func (w namedNotFound) WriteHeader(status int) {
	if status == http.StatusNotFound {
		logUnserved("not_found_page", w.host, "reference", w.Header().Get(referenceHeader))
	}
	w.ResponseWriter.WriteHeader(status)
}

// oneConnListener hands out a single connection, then reports closed once it ends.
type oneConnListener struct {
	conn net.Conn
	done chan struct{}
	once sync.Once
}

func (l *oneConnListener) Accept() (net.Conn, error) {
	if l.done == nil {
		l.done = make(chan struct{})
		return &closeNotifyConn{Conn: l.conn, closed: func() { l.once.Do(func() { close(l.done) }) }}, nil
	}
	<-l.done
	return nil, net.ErrClosed
}
func (l *oneConnListener) Close() error   { return nil }
func (l *oneConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

type closeNotifyConn struct {
	net.Conn
	closed func()
}

func (c *closeNotifyConn) Close() error { err := c.Conn.Close(); c.closed(); return err }
