package edgehttp

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/forward"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// Forwarder passes a visitor this node cannot serve to the node that can (forward.Mesh).
type Forwarder interface {
	Holders(key string) []string
	Forward(ctx context.Context, conn net.Conn, key string) error
}

// startingForwarder is a Forwarder that knows when its peer and holder state has first loaded (forward.Mesh).
type startingForwarder interface {
	Starting() bool
	AwaitSeeded(ctx context.Context) bool
}

// startupSeedWait bounds how long a visitor waits on a fresh node's first holder load before a retryable answer.
const startupSeedWait = 2 * time.Second

// forwarderStarting reports whether hooks forward but have not loaded who holds which name yet.
func forwarderStarting(hooks *ForwardHooks) bool {
	if hooks == nil || hooks.Forwarder == nil {
		return false
	}
	s, ok := hooks.Forwarder.(startingForwarder)
	return ok && s.Starting()
}

// MeshAcceptor takes an inbound node link (forward.Mesh). It owns the connection once it returns nil.
type MeshAcceptor interface{ Accept(conn net.Conn) error }

// ForwardHooks make a SharedTLSListener forward. A node that does not forward (self-hosted, forward_enabled off)
// sets none, and the listener behaves as before.
type ForwardHooks struct {
	Forwarder Forwarder
	Mesh      MeshAcceptor
}

// SetForwarding installs the forwarding hooks; it may be called while the listener serves.
func (l *SharedTLSListener) SetForwarding(hooks ForwardHooks) { l.hooks.Store(&hooks) }

// Inject serves a visitor another node forwarded: conn carries the visitor's bytes from its ClientHello on. It applies the visitor's
// handshake rate (forward.ErrBusy over it) and dispatches the connection as forwarded, which is never forwarded again.
// It refuses (forward.ErrDraining) only once the listener has ended; a draining edge that closed its listener still serves the visitors its HTTP server accepts.
// On nil Inject owns conn.
func (l *SharedTLSListener) Inject(conn net.Conn, visitor net.Addr) error {
	if host, _, err := net.SplitHostPort(visitor.String()); err == nil {
		if _, ok := l.handshakes.Admit(host, false); !ok {
			l.logClosed("handshake_rate", "")
			l.observe("tls_handshake_rate", errHandshakeRate)
			return forward.ErrBusy
		}
	}
	l.mu.Lock()
	if l.ctx.Err() != nil {
		l.mu.Unlock()
		return forward.ErrDraining
	}
	l.workers.Add(1)
	l.mu.Unlock()
	l.startDispatch(conn, true, false)
	return nil
}

// forwardVisitor passes the visitor to the node that holds host. It reports whether it took ownership of the
// connection; false (no forwarding, no holder) leaves the visitor to the local paths.
func (l *SharedTLSListener) forwardVisitor(hooks *ForwardHooks, conn, replay net.Conn, host string) bool {
	if hooks == nil || hooks.Forwarder == nil {
		return false
	}
	holders := hooks.Forwarder.Holders(host)
	if len(holders) == 0 {
		// A fresh node may not know the holder yet: wait briefly for its first load, then look again.
		if !forwarderStarting(hooks) {
			return false
		}
		ctx, cancel := context.WithTimeout(l.ctx, startupSeedWait)
		hooks.Forwarder.(startingForwarder).AwaitSeeded(ctx)
		cancel()
		if holders = hooks.Forwarder.Holders(host); len(holders) == 0 {
			return false
		}
	}
	logForwarded(host, holders)
	// Not a listener worker: run waits for its workers when the listener closes, and a forwarded visitor must outlive a
	// drain (the mesh ends it, not the listener).
	go func() {
		defer safego.Report()
		defer conn.Close()
		if err := hooks.Forwarder.Forward(l.ctx, replay, host); err != nil {
			l.forwardFailed(replay, host, err)
		}
	}()
	return true
}

// forwardFailed reports a forward that no holder took and answers the visitor, who has been sent nothing yet.
func (l *SharedTLSListener) forwardFailed(replay net.Conn, host string, err error) {
	stage := forward.StageLookup
	var failure *forward.Failure
	if errors.As(err, &failure) {
		stage = failure.Stage
	}
	if l.holdableName != nil && l.holdableName(host) {
		logUnserved("forward_failed", host, "no_holder", errors.Is(err, forward.ErrNoHolder), "at", stage, "sync_age_ms", syncAge(l.authority))
	}
	if l.unknown == nil {
		l.observe(stage, err)
		return
	}
	if errors.Is(err, forward.ErrNoHolder) {
		serveNotFoundPage(replay, l.unknown, l.browser, host)
		return
	}
	// The visitor's 503 page is this failure's one event, under the reference the visitor sees (SetErrorPageReporter).
	serveBrandedPage(replay, l.unknown, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Connection", "close")
		writeErrorPage(w, http.StatusServiceUnavailable, forwardUnavailableMessage)
	})
}

// serveBrandedPage answers one connection with a page over TLS, bounded to 10 s. It does not pass the request
// telemetry handler, so it names the answering node itself (edgeNodeHeader, as that handler does for every other response).
func serveBrandedPage(conn net.Conn, config *tls.Config, handler http.HandlerFunc) {
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	named := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id := currentNodeID(); id != "" {
			w.Header().Set(edgeNodeHeader, id)
		}
		handler(w, r)
	})
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: httpaccess.Wrap(httpaccess.Options{Server: "branded_page", HashHost: true}, named)}
	server.SetKeepAlivesEnabled(false)
	_ = server.Serve(&oneConnListener{conn: tls.Server(conn, config)})
}

// hostAdmission is the listener's decision about a TLS server name: what the authority snapshot says and which path
// serves it. dispatch acts on it; Admit only asks whether it serves.
type hostAdmission struct {
	decisions           []connectorprotocol.IngressDecision
	https               bool
	infrastructureHTTPS bool
	authorizedHTTPS     bool
	// decisionOnly marks a name authorized only by a cached ingress decision for this node: no carrier here admits it,
	// and it is neither withheld nor its owner offline. The decision outlives a carrier that left until the server's
	// next snapshot (and is renewed locally while out of sync), so dispatch forwards such a name to a peer that holds it.
	decisionOnly bool
	selected     *connectorprotocol.IngressDecision // the TLS passthrough decision, when that is the path
	// refused and routeID say why the name was not resolved, for the edge_tls_visitor_closed line.
	refused, routeID string
	// authority says how the exact preview authority answered a carrier-attached name ("" when it was not asked),
	// for the preview_unserved line only.
	authority string
}

// resolveHost decides how host is served from the current authority; false means it is denied (the connection is
// dropped). It takes no connection and waits for nothing, so dispatch and Admit share it.
func (l *SharedTLSListener) resolveHost(host string) (hostAdmission, bool) {
	if host != "" && host == l.carrierTunnelHostname {
		// The node's own tunnel name, like its infrastructure name: no route's decision or a control outage changes it.
		return hostAdmission{https: true, infrastructureHTTPS: true}, true
	}
	ctx, cancel := context.WithTimeout(l.ctx, 2*time.Second)
	decisions, err := l.authority.SnapshotForHost(ctx, host)
	cancel()
	https := l.httpsHostname(host)
	infrastructureHTTPS := host == l.infrastructureHostname && https
	if err != nil {
		l.observe("public_tcp_reconcile", err)
		// This exact installation name is reserved for HTTPS by server authority.
		// Keep health/installation verification usable during control outages;
		// dynamic route names must never fall back when authority is unavailable.
		if !infrastructureHTTPS {
			return hostAdmission{refused: "authority_unavailable"}, false
		}
		decisions = nil
	}
	// Customer aliases need ingress authority even when the route matcher names
	// a different host. Configuration membership cannot grant TLS ownership;
	// only live server-admitted runtime/private carriers supply that exception.
	authority := ""
	admitted := l.admittedHTTPSHostname != nil && l.admittedHTTPSHostname(host)
	authorizedHTTPS := admitted
	for _, decision := range decisions {
		if decision.Binding.Protocol == "http" && decision.Binding.Hostname == host {
			if decision.Validate(time.Now().UTC()) != nil {
				return hostAdmission{refused: "http_decision_invalid", routeID: decision.Binding.RouteID}, false
			}
			authorizedHTTPS = true
		}
	}
	decisionOnly := authorizedHTTPS && !admitted
	// A route an operator took down still gets TLS: the HTTP layer answers it with the takedown page
	// (451 or 403) rather than a dead connection.
	if !authorizedHTTPS && https {
		if taken, ok := l.authority.(interface{ Withheld(string) bool }); ok && taken.Withheld(host) {
			authorizedHTTPS = true
		}
	}
	if decisionOnly {
		if taken, ok := l.authority.(interface{ Withheld(string) bool }); ok && taken.Withheld(host) {
			decisionOnly = false
		} else if offline, ok := l.authority.(interface{ OwnerOffline(string) bool }); ok && offline.OwnerOffline(host) {
			decisionOnly = false
		}
	}
	// A preview whose owner machine is asleep gets TLS for its "machine offline" page. Its carrier is gone, so the
	// route matcher no longer names it (https is false): the server's offline list is the authority for the name.
	// A route the server withheld for its own failure gets TLS the same way, for its 503 page instead of a close.
	if !authorizedHTTPS {
		if offline, ok := l.authority.(interface{ OwnerOffline(string) bool }); ok && offline.OwnerOffline(host) {
			authorizedHTTPS = true
		} else if failed, ok := l.authority.(interface{ Unavailable(string) bool }); ok && failed.Unavailable(host) {
			authorizedHTTPS = true
		}
	}
	// The locally admitted public preview may become ready after the cached
	// complete snapshot was fetched. Refresh its exact authority before any TLS
	// writes, then inspect every binding for this hostname for protocol conflicts.
	if !authorizedHTTPS && !infrastructureHTTPS && https && l.previewHTTPSAuthority != nil {
		refresh, stop := context.WithTimeout(l.ctx, 2*time.Second)
		defer stop()
		authErr := l.previewHTTPSAuthority(refresh, host)
		authority = authorityOutcome(authErr)
		if err := authErr; err == nil {
			decisions, err = l.authority.SnapshotForHost(refresh, host)
			if err != nil {
				return hostAdmission{refused: "authority_unavailable"}, false
			}
			// A listed public preview (P3b) has no public decision by design: the authority passed on its live public
			// carrier route alone, and every request then signs in. Its name is served here (R7 c2: without this the
			// edge answered every signed-in viewer from the not-found handler, 404).
			if l.previewSignIn(host) {
				authorizedHTTPS = true
			}
			for _, decision := range decisions {
				if decision.Binding.Protocol == "http" && decision.Binding.Hostname == host {
					if decision.Validate(time.Now().UTC()) != nil {
						return hostAdmission{refused: "http_decision_invalid", routeID: decision.Binding.RouteID}, false
					}
					authorizedHTTPS = true
				}
			}
		}
	}
	var selected *connectorprotocol.IngressDecision
	for _, d := range decisions {
		if d.Binding.Protocol != "tls" || d.Binding.Hostname != host {
			continue
		}
		// Invalid/expired TLS authority is a denial, never an HTTPS fallback.
		if https || authorizedHTTPS || selected != nil || d.Binding.PublicPort != 443 || d.Binding.ListenerID != "listener_tls_443" {
			return hostAdmission{refused: "tls_name_conflict", routeID: d.Binding.RouteID}, false
		}
		if d.Validate(time.Now().UTC()) != nil {
			return hostAdmission{refused: "tls_decision_invalid", routeID: d.Binding.RouteID}, false
		}
		current := d
		selected = &current
	}
	return hostAdmission{decisions: decisions, https: https, infrastructureHTTPS: infrastructureHTTPS, authorizedHTTPS: authorizedHTTPS, decisionOnly: decisionOnly, selected: selected, authority: authority}, true
}

// awaitsAuthority: the carrier is attached here and the server has not answered for it yet (its lookup timed out, or its
// decision is not published yet), so dispatch waits for that answer instead of a 404.
func (a hostAdmission) awaitsAuthority() bool {
	return a.https && (a.authority == "timeout" || a.authority == "pending")
}

// authorityOutcome names an exact preview authority answer for the preview_unserved line, never its text.
func authorityOutcome(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, control.ErrPreviewPending):
		return "pending"
	case errors.Is(err, connectorprotocol.ErrIngressDenied):
		return "denied"
	case errors.Is(err, control.ErrControlInvalid):
		return "invalid"
	case errors.Is(err, control.ErrControlUnavailable):
		return "unavailable"
	}
	return "other"
}

// ServerName is the SNI of a visitor's ClientHello, by the listener's own inspection. It reads memory only, so it
// does not depend on the listener's context: a draining listener must still be able to tell draining from not-held.
func (l *SharedTLSListener) ServerName(hello []byte) (string, error) {
	_, info, err := inspectClientHello(context.Background(), &helloBytesConn{r: bytes.NewReader(hello)}, l.infrastructureHostname, false)
	return info.host, err
}

// Admit reports whether this listener serves host now, by dispatch's own authority decision, before any visitor is
// acknowledged (a hold for a route that is not yet attached is not waited for: the forwarder tries another node).
func (l *SharedTLSListener) Admit(host string) error {
	if l.ctx.Err() != nil {
		return forward.ErrDraining // as Inject: an ended listener is draining, not a holder that lost the name
	}
	adm, ok := l.resolveHost(host)
	// The carrier is attached here but the server's answer timed out or does not list it yet: take the visitor, dispatch
	// waits for that answer (awaitAdmission); refusing gave the forwarding node's 503 (12-03 anvit 17:36Z, us-west-1 authority=timeout).
	if ok && adm.awaitsAuthority() {
		return nil
	}
	if !ok || !(adm.selected != nil || adm.authorizedHTTPS || adm.infrastructureHTTPS) {
		if l.holdableName != nil && l.holdableName(host) {
			logUnserved("forward_refused", host, "resolved", ok, "carrier_route", adm.https, "decisions", len(adm.decisions), "sync_age_ms", syncAge(l.authority))
		}
		return errNotServed
	}
	// A cached decision without a carrier here: refuse, so the forwarder tries the peer that holds the carrier now
	// (a forwarded visitor is never forwarded again, and would get this node's 503).
	if adm.decisionOnly && !adm.https && !adm.infrastructureHTTPS {
		return errNotServed
	}
	return nil
}

// http3AttachWait bounds how long an HTTP/3 handshake waits for this node to come to hold a name a peer already
// serves: under the visitor's own QUIC handshake timeout (quic-go's default is 5 s).
const http3AttachWait = 3 * time.Second

// AdmitHTTP3 reports whether HTTP/3 may answer host here. HTTP/3 is never forwarded, so it takes only names this node
// serves. A preview turns ready when its first edge holds it and the others attach within a second or so; until then a
// TCP visitor of one of them is forwarded to a holder, while HTTP/3 was refused at once (CRYPTO_ERROR 0x150, roll #9
// preview-protocols:apple). So when a peer holds a name of ours, the handshake waits, bounded in time and in number
// (HTTP/3's own hold set: a UDP client cannot use up the TCP takeover holds), for this node to hold it too. The wait
// reads memory only (the local carrier), so a slow control plane cannot stretch it.
func (l *SharedTLSListener) AdmitHTTP3(host string) bool {
	if l.ServesHTTPS(host) {
		return true
	}
	hooks := l.hooks.Load()
	if hooks == nil || hooks.Forwarder == nil || len(hooks.Forwarder.Holders(host)) == 0 || l.holdableName == nil || !l.holdableName(host) {
		return false
	}
	release, ok := l.http3Held.acquire(host, false)
	if !ok {
		return false
	}
	defer release()
	deadline := time.After(http3AttachWait)
	for {
		select {
		case <-l.ctx.Done():
			return false
		case <-deadline:
			return false
		case <-time.After(routeHoldPoll):
		}
		if l.httpsHostname(host) || l.admittedHTTPSHostname != nil && l.admittedHTTPSHostname(host) {
			return l.ServesHTTPS(host)
		}
	}
}

// ServesHTTPS reports whether dispatch would terminate TLS for host here: the name is admitted by an attached carrier
// or a current ingress decision, or it is the infrastructure name (a TLS-passthrough name is not: it never terminates).
func (l *SharedTLSListener) ServesHTTPS(host string) bool {
	adm, ok := l.resolveHost(host)
	return ok && (adm.authorizedHTTPS || adm.infrastructureHTTPS)
}

var errNotServed = errors.New("this node does not serve the name")

// helloBytesConn feeds a captured ClientHello to inspectClientHello; it never writes or blocks.
type helloBytesConn struct{ r *bytes.Reader }

func (c *helloBytesConn) Read(p []byte) (int, error)     { return c.r.Read(p) }
func (*helloBytesConn) Write([]byte) (int, error)        { return 0, io.ErrClosedPipe }
func (*helloBytesConn) Close() error                     { return nil }
func (*helloBytesConn) CloseWrite() error                { return nil }
func (*helloBytesConn) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (*helloBytesConn) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (*helloBytesConn) SetDeadline(time.Time) error      { return nil }
func (*helloBytesConn) SetReadDeadline(time.Time) error  { return nil }
func (*helloBytesConn) SetWriteDeadline(time.Time) error { return nil }

// ServerName and Admit on PublicTCPListeners serve the shared TLS listener; without one the node serves nothing.
func (p *PublicTCPListeners) ServerName(hello []byte) (string, error) {
	if shared := p.shared(); shared != nil {
		return shared.ServerName(hello)
	}
	return "", errNotServed
}

func (p *PublicTCPListeners) Admit(host string) error {
	if shared := p.shared(); shared != nil {
		return shared.Admit(host)
	}
	return errNotServed
}

func (p *PublicTCPListeners) shared() *SharedTLSListener {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sharedTLS
}

// serveStartingPage answers a name a starting node cannot place yet: retryable, never a definitive not-found.
func serveStartingPage(conn net.Conn, config *tls.Config) {
	serveBrandedPage(conn, config, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		writeRefusal(w, r, http.StatusServiceUnavailable, "edge_starting", "Starting", edgeStartingMessage, 2*time.Second)
	})
}
