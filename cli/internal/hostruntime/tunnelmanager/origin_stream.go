package tunnelmanager

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/connector"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hoststate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/originhealth"
	"github.com/pinksaucepasta/paperboat/cli/internal/inspector"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	maximumOriginRequestHeaderBytes  = 64 << 10
	maximumOriginResponseHeaderBytes = 64 << 10
)

// OriginStreamForwarder owns the one accept loop for a durable tunnel data
// carrier. It binds every stream to the authenticated carrier identity and an
// exact active route before any origin dial occurs.
//
// Inspector is the optional shared daemon-local capture store for HTTP(S)
// routes in both ephemeral and durable tunnels. When nil, forwarding runs
// unchanged. When set, enabled resources capture sanitized records
// without blocking, delaying or altering streaming; a full store drops the
// capture, never the traffic. Raw TCP never captures bodies.
//
// Registry is the optional current replay-binding registry owned by the same
// daemon inspector service. When set alongside Inspector, each authorized
// stream refreshes the resource's current target-bound replay binding, so
// deliberate replay rechecks live authority instead of trusting retained
// bytes. A removed route stops refreshing and goes stale within its
// authority lifetime.
//
// CaptureIdentity overrides the capture/replay identity for forwarding paths
// whose carrier route is not the product resource. Ephemeral tunnel leases
// are owner-addressed by lease ID with the uniform lease generation (matching
// the native private binding pattern); their carrier route is an opaque
// server hash owners never see. When nil, capture keys to route.ID with the
// admitted decision generations (durable tunnels).
type OriginStreamForwarder struct {
	Transport        *OriginHTTPTransport
	IngressAuthority func(context.Context, connectorprotocol.StreamOpen, connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error)
	Inspector        *inspector.Store
	InspectorHTTP    AuthenticatedInspectorHTTP
	Registry         *inspector.Registry
	CaptureIdentity  *CaptureIdentity
	// EngineRoutes: the routes ride the agent's runtime carrier. The edge
	// confirms them with connector_ready streams; a public stream (HTTP or tcp_public) carries no
	// ingress decision, and only an http_browser stream does, checked with IngressAuthority (4.4).
	EngineRoutes bool
	// Restricted: the engine tunnel is team or private, so every stream must be an http_browser
	// stream with a decision the agent re-checks; a plain public stream is refused.
	Restricted bool
	// BeginStream, when set, is told of every forwarded stream and bounds it: an on-demand tunnel ends after its last one.
	BeginStream func(context.Context) (context.Context, func())
	// UDP serves the public UDP routes; their clients outlive this forwarder and its carrier.
	UDP *UDPOrigins
	// cutAfter replaces inspector.CutAfter in tests.
	cutAfter time.Duration
}

// RouteTargetAllowed reports whether a route may reach its target from here: this machine itself, or another device as the
// published service the server filled in (or for a private TCP tunnel). A free-typed address elsewhere is never dialed.
func RouteTargetAllowed(route hoststate.TunnelConfigRoute) bool {
	return route.Protocol == "tcp_private" || route.OriginScheme == "unix" || route.OriginScheme == "file" ||
		connectorprotocol.OriginHostIsLoopback(route.OriginAddress) || connectorprotocol.ServiceOriginAllowed(route.ServiceID, route.OriginAddress)
}

// opaqueTCP reports a TCP, TLS passthrough or private TCP route: its streams are bytes to a tcp origin.
func opaqueTCP(route hoststate.TunnelConfigRoute) bool {
	return route.Protocol == "tcp" || route.Protocol == "tls" || route.Protocol == "tcp_private"
}

// tcpStreamKind is the stream kind the edge opens for an opaque TCP route. A private TCP stream is
// opened only after the edge authorized the accessor's signed grant for exactly this route. The edge asks the server
// again every second and on every access change, and ends the stream once access is gone (PrivateAccessStreamBridge).
func tcpStreamKind(route hoststate.TunnelConfigRoute) string {
	if route.Protocol == "tcp_private" {
		return "tcp_private"
	}
	return "tcp_public"
}

// CaptureIdentity is the product resource identity for inspector capture and
// replay when it differs from the carrier route.
type CaptureIdentity struct {
	ResourceID         string
	ResourceGeneration uint64
	RouteGeneration    uint64
	TargetGeneration   uint64
	ExpiresAt          time.Time
}

func (id *CaptureIdentity) valid() bool {
	return id != nil && strings.TrimSpace(id.ResourceID) != "" && len(id.ResourceID) <= 256 &&
		id.ResourceGeneration > 0 && id.RouteGeneration > 0 && id.TargetGeneration > 0 && !id.ExpiresAt.IsZero()
}

type RunningOriginStreams struct {
	cancel    context.CancelFunc
	done      chan struct{}
	once      sync.Once
	wg        sync.WaitGroup
	transport *OriginHTTPTransport
}

// StreamSource yields a carrier's inbound streams: the carrier itself, or one route's share of a
// carrier whose streams are routed by a hub (the agent's runtime carrier).
type StreamSource interface {
	AcceptStream(context.Context) (*connector.DataCarrierStream, connector.StreamOpen, error)
}

func (f OriginStreamForwarder) Start(parent context.Context, active *connector.ActiveDataCarrier, routes []hoststate.TunnelConfigRoute) (*RunningOriginStreams, error) {
	if active == nil {
		return nil, ErrInvalidConfig
	}
	identity, ok := active.Identity()
	if !ok {
		return nil, ErrInvalidConfig
	}
	return f.StartFrom(parent, active, identity, routes)
}

// StartFrom serves routes from source, whose streams belong to the carrier with identity.
func (f OriginStreamForwarder) StartFrom(parent context.Context, source StreamSource, identity connector.DataCarrierIdentity, routes []hoststate.TunnelConfigRoute) (*RunningOriginStreams, error) {
	if parent == nil || source == nil || f.Transport == nil || len(routes) == 0 {
		return nil, ErrInvalidConfig
	}
	byID := make(map[string]hoststate.TunnelConfigRoute, len(routes))
	for _, route := range routes {
		if route.DesiredState == "active" {
			byID[route.ID] = route
		}
	}
	if len(byID) == 0 {
		return nil, ErrInvalidConfig
	}
	ctx, cancel := context.WithCancel(parent)
	transport := f.Transport.newGeneration()
	if len(byID) == 1 && f.CaptureIdentity.valid() {
		// Captures outlive a reconnect: they can be replayed at once, not only after the next request.
		for _, route := range byID {
			f.registerReplay(f.CaptureIdentity.ResourceID, route, transport, [3]uint64{f.CaptureIdentity.ResourceGeneration, f.CaptureIdentity.RouteGeneration, f.CaptureIdentity.TargetGeneration}, f.CaptureIdentity.ExpiresAt)
		}
	}
	running := &RunningOriginStreams{cancel: cancel, done: make(chan struct{}), transport: transport}
	go func() {
		defer safego.Report()
		f.serve(ctx, source, identity, byID, running, transport)
		running.wg.Wait()
		close(running.done)
	}()
	return running, nil
}

// maximumInspectorStreams bounds the inspector requests one tunnel answers at a time on a carrier.
const maximumInspectorStreams = 16

func (f OriginStreamForwarder) serve(ctx context.Context, active StreamSource, identity connector.DataCarrierIdentity, routes map[string]hoststate.TunnelConfigRoute, running *RunningOriginStreams, transport *OriginHTTPTransport) {
	permits := make(map[string]chan struct{}, len(routes))
	for id, route := range routes {
		if route.MaxConcurrentStreams > 0 {
			permits[id] = make(chan struct{}, route.MaxConcurrentStreams)
		}
	}
	inspecting := make(chan struct{}, maximumInspectorStreams)
	for {
		stream, open, err := active.AcceptStream(ctx)
		if err != nil {
			logOriginStreamFailure(ctx, "stream_accept", err)
			return
		}
		if open.Validate() != nil {
			open, err = connectorprotocol.ReadStreamOpen(stream)
			if err != nil {
				_ = stream.Close()
				continue
			}
		}
		if open.AccountID != identity.AccountID || open.TunnelID != identity.TunnelID || open.ConnectorID != identity.ConnectorID || open.SessionID != identity.SessionID || open.ProcessGeneration != identity.ProcessGeneration || open.Generation != identity.Generation {
			refuseOriginStream(ctx, open, "identity_binding")
			_ = stream.Close()
			continue
		}
		if open.Kind == connectorprotocol.InspectorHTTP {
			if f.InspectorHTTP == nil {
				_ = stream.Close()
				continue
			}
			if _, ok := routes[open.RouteID]; !ok {
				_ = stream.Close()
				continue
			}
			select {
			case inspecting <- struct{}{}:
			default:
				_ = stream.Close()
				continue
			}
			running.wg.Add(1)
			go func() {
				defer safego.Report()
				defer running.wg.Done()
				defer func() { <-inspecting }()
				defer stream.Close()
				streamCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
				defer cancel()
				stop := context.AfterFunc(streamCtx, func() { _ = stream.Close() })
				defer stop()
				_ = ServeInspectorStream(streamCtx, stream, open, f.InspectorHTTP)
			}()
			continue
		}
		route, ok := routes[open.RouteID]
		if ok && open.Kind == "connector_ready" && (f.IngressAuthority != nil || f.EngineRoutes) {
			// Local origin probing has already passed before this generation
			// starts accepting streams. This confirms that exact ready carrier;
			// it cannot forward payloads or initiate an origin probe.
			stopWrite := time.AfterFunc(2*time.Second, func() { _ = stream.Close() })
			_, _ = stream.Write([]byte{1})
			stopWrite.Stop()
			_ = stream.Close()
			continue
		}
		if ok && !RouteTargetAllowed(route) {
			refuseOriginStream(ctx, open, "target_blocked")
			_ = stream.Close()
			continue
		}
		if !ok || !(route.Protocol == "http" && validOriginStreamKind(open.Kind) || opaqueTCP(route) && open.Kind == tcpStreamKind(route) && (f.IngressAuthority != nil || f.EngineRoutes) ||
			route.Protocol == "udp" && open.Kind == connectorprotocol.UDPPublic && f.EngineRoutes && f.UDP != nil && !f.Restricted) {
			refuseOriginStream(ctx, open, "route_binding")
			_ = stream.Close()
			continue
		}
		if open.Kind == "http_browser" && f.IngressAuthority == nil || f.Restricted && route.Protocol == "http" && open.Kind != "http_browser" {
			refuseOriginStream(ctx, open, "audience")
			_ = stream.Close()
			continue
		}
		permit := permits[route.ID]
		running.wg.Add(1)
		go func() {
			defer safego.Report()
			defer running.wg.Done()
			defer stream.Close()
			// Every stream served ends here; a failed one gets its one line.
			endCtx, end := beginOriginStream(ctx, route.ID, open.Kind, open.RequestID)
			fallback, failure := "http_forward", error(nil)
			defer func() { end.finish(ctx, fallback, failure) }()
			// The accept loop never waits: a full route makes only this stream wait for the permit.
			// A route without a stream limit has no permits.
			if permit != nil {
				if !acquireRoutePermit(ctx, permit, routePermitWait) {
					end.record("route_permit", errRoutePermit)
					return
				}
				defer func() { <-permit }()
			}
			stopCancel := context.AfterFunc(ctx, func() { _ = stream.Close() })
			defer stopCancel()
			// The edge's reference for this visitor request: every line about this stream carries it.
			streamCtx := supportref.WithContext(endCtx, open.SupportReference)
			if f.BeginStream != nil {
				counted, ended := f.BeginStream(streamCtx)
				defer ended()
				stopStream := context.AfterFunc(counted, func() { _ = stream.Close() })
				defer stopStream()
				streamCtx = counted
			}
			if f.IngressAuthority != nil && (!f.EngineRoutes || open.Kind == "http_browser") {
				// The carrier stream itself, not a wrapper: admission checks the edge it arrived from.
				authorized, release, err := f.admitIngress(streamCtx, stream, open, route)
				if err != nil {
					fallback, failure = "ingress", err
					return
				}
				defer release()
				streamCtx = authorized
			}
			if route.Protocol == "udp" {
				fallback, failure = "udp_forward", f.UDP.Serve(streamCtx, stream, open, route)
				return
			}
			bounded := boundedOriginStream(countedOriginStream{stream, end}, route)
			if opaqueTCP(route) {
				fallback = "tcp_forward"
				failure = f.serveTCP(streamCtx, bounded, route)
			} else {
				failure = f.serveHTTP(streamCtx, bounded, route, transport)
			}
		}()
	}
}

// routePermitWait is how long a stream offered to a full route waits for a permit before it is refused. A
// route near its limit frees a permit within milliseconds when clients disconnect, so a second burst
// that arrives right after a near-full one is served, not refused. It matches the edge's
// stream permit wait (edge/internal/datacarrier streamPermitWait).
const routePermitWait = time.Second

func acquireRoutePermit(ctx context.Context, permit chan struct{}, wait time.Duration) bool {
	select {
	case permit <- struct{}{}:
		return true
	default:
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case permit <- struct{}{}:
		return true
	case <-timer.C:
		return false
	case <-ctx.Done():
		return false
	}
}

func validOriginStreamKind(kind string) bool {
	switch kind {
	case "http_browser", "http", "https", "h2c", "websocket", "sse", "grpc":
		return true
	default:
		return false
	}
}

func (f OriginStreamForwarder) serveHTTP(ctx context.Context, stream io.ReadWriteCloser, route hoststate.TunnelConfigRoute, transport *OriginHTTPTransport) error {
	reader := bufio.NewReader(&originHeaderReader{reader: stream, remaining: maximumOriginRequestHeaderBytes})
	request, err := http.ReadRequest(reader)
	if err != nil {
		logOriginStreamFailure(ctx, "http_read", err)
		return errors.Join(ErrOriginRequestInvalid, err)
	}
	defer request.Body.Close()
	request = request.WithContext(ctx)
	if err := validateIngressHTTPRequest(ctx, request); err != nil {
		logOriginStreamFailure(ctx, "host_path_binding", err)
		return err
	}
	return f.roundTripAndRespond(ctx, stream, reader, route, transport, request)
}

// roundTripAndRespond forwards one parsed request to its origin. Inspector
// capture, when enabled for route.ID, taps bounded body prefixes through
// TeeReaders so streaming, backpressure and cancellation are preserved: the
// taps never buffer a full body, never block forwarding, and a dropped store
// insert never fails the origin exchange.
func (f OriginStreamForwarder) roundTripAndRespond(ctx context.Context, stream io.ReadWriteCloser, reader *bufio.Reader, route hoststate.TunnelConfigRoute, transport *OriginHTTPTransport, request *http.Request) error {
	pending, capture := f.beginCapture(ctx, route, transport)
	if pending == nil {
		response, err := transport.RoundTrip(ctx, route, request)
		if err != nil {
			logOriginStreamFailure(ctx, "origin_roundtrip", err)
			return writeOriginFailure(stream, err)
		}
		defer response.Body.Close()
		err = writeOriginResponse(ctx, stream, reader, request, response)
		if err != nil {
			logOriginStreamFailure(ctx, "http_write", err)
		}
		return err
	}
	return f.exchange(ctx, stream, reader, route, transport, request, pending, capture)
}

// ServePublicHTTP forwards one unauthenticated public HTTP request to its
// origin with inspector capture under the caller's product identity. The
// caller authorized the public route itself (public publication is owner
// authority); identity supplies the resource generations and expiry. The
// reader carries any bytes the caller already peeked for protocol sniffing.
// Upgrades and streams are recorded unsupported; malformed HTTP gets a minimal
// 400 without ever presenting a partial capture. A supplied Registry uses the
// caller-owned transport; temporary tunnel leaves it nil and registers its own lease
// forwarder because its per-stream transport closes after this exchange.
func (f OriginStreamForwarder) ServePublicHTTP(ctx context.Context, stream io.ReadWriteCloser, reader *bufio.Reader, route hoststate.TunnelConfigRoute, identity CaptureIdentity) (result error) {
	if f.Transport == nil || f.Inspector == nil || stream == nil || ctx == nil || reader == nil || route.Protocol != "http" || !identity.valid() {
		return ErrOriginRequestInvalid
	}
	endCtx, end := beginOriginStream(ctx, route.ID, "http", "")
	defer func() { end.finish(ctx, "http_forward", result) }()
	stream = countedOriginStream{stream, end}
	request, err := http.ReadRequest(bufio.NewReader(&originHeaderReader{reader: reader, remaining: maximumOriginRequestHeaderBytes}))
	if err != nil {
		end.record("http_read", err)
		_, _ = io.WriteString(stream, "HTTP/1.1 400 Bad Request\r\nConnection: close\r\nContent-Length: 0\r\n\r\n")
		return errors.Join(ErrOriginRequestInvalid, err)
	}
	defer request.Body.Close()
	f.CaptureIdentity = &identity
	return f.roundTripAndRespond(endCtx, stream, reader, route, f.Transport, request.WithContext(endCtx))
}

// exchange forwards one parsed request with bounded capture taps. Forwarding
// never waits for capture; a dropped store insert never fails the exchange.
func (f OriginStreamForwarder) exchange(ctx context.Context, stream io.ReadWriteCloser, reader *bufio.Reader, route hoststate.TunnelConfigRoute, transport *OriginHTTPTransport, request *http.Request, pending *inspector.Pending, capture *inspectorCapture) error {
	begun := time.Now()
	pending.Describe(request.Method, requestURLString(request))
	requestTap := pending.RequestBodyTap()
	var rawPrefix []byte
	if pending.RawEnabled() {
		rawPrefix = buildRawRequest(request, nil)
	}
	rawTap := pending.RawRequestTap(rawPrefix)
	originalBody := request.Body
	tracked := &captureRequestReader{reader: io.TeeReader(originalBody, io.MultiWriter(requestTap, rawTap)), expected: request.ContentLength}
	forwarded := &forwardedRequestBody{Reader: tracked}
	request.Body = forwarded
	response, err := transport.RoundTrip(ctx, route, request)
	if err != nil {
		logOriginStreamFailure(ctx, "origin_roundtrip", err)
		if pending.RawEnabled() && tracked.read.Load() == 0 && forwarded.closed.Load() && request.ContentLength > 0 && request.ContentLength <= inspector.RawMaxBytes {
			// The service was never reached, so its request body is still unread: keep it for a replay. Only one of a known,
			// kept size: the visitor's error page never waits for anything else.
			_, _ = io.CopyN(io.Discard, tracked, inspector.RawMaxBytes)
		}
		capture.finishError(request, err, requestTap, rawTap, !tracked.complete())
		return writeOriginFailure(stream, err)
	}
	respondedAt := time.Now().UTC()
	defer response.Body.Close()
	if response.StatusCode == http.StatusSwitchingProtocols {
		capture.finishUpgrade(request, response)
		err := writeOriginResponse(ctx, stream, reader, request, response)
		if err != nil {
			logOriginStreamFailure(ctx, "http_write", err)
		}
		return err
	}
	responseTap := pending.ResponseBodyTap()
	originalResponse := response.Body
	response.Body = &tapReadCloser{Reader: responseTap.TapReader(originalResponse), closer: originalResponse}
	var recorded sync.Once
	record := func(cut bool, writeErr error) {
		recorded.Do(func() {
			capture.finish(request, response, respondedAt, requestTap, responseTap, rawTap, !tracked.complete(), cut, writeErr)
		})
	}
	if pending != nil {
		// An answer may run for hours (an event stream): it is recorded with what has arrived, and goes on.
		cut := time.AfterFunc(cmp.Or(f.cutAfter, inspector.CutAfter)-time.Since(begun), func() { defer safego.Report(); record(true, nil) })
		defer cut.Stop()
	}
	writeErr := writeOriginResponse(ctx, stream, reader, request, response)
	record(false, writeErr)
	if writeErr != nil {
		logOriginStreamFailure(ctx, "http_write", writeErr)
	}
	return writeErr
}

// The HTTP transport may return an early response before consuming the entire
// request. Such a request cannot become replayable from its captured prefix.
type captureRequestReader struct {
	reader   io.Reader
	expected int64
	read     atomic.Int64
	eof      atomic.Bool
}

func (r *captureRequestReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.read.Add(int64(n))
	if err == io.EOF {
		r.eof.Store(true)
	}
	return n, err
}
func (r *captureRequestReader) complete() bool {
	return r.eof.Load() || (r.expected >= 0 && r.read.Load() == r.expected)
}

// forwardedRequestBody is the body the origin transport reads. Its Close stops the transport's reads and leaves the
// visitor's body open; the stream's owner closes that.
type forwardedRequestBody struct {
	io.Reader
	closed atomic.Bool
}

func (b *forwardedRequestBody) Read(p []byte) (int, error) {
	if b.closed.Load() {
		return 0, http.ErrBodyReadAfterClose
	}
	return b.Reader.Read(p)
}

func (b *forwardedRequestBody) Close() error {
	b.closed.Store(true)
	return nil
}

// tapReadCloser forwards reads through a capture tap while preserving the
// original body's Close for transport connection reuse.
type tapReadCloser struct {
	io.Reader
	closer io.Closer
}

func (t *tapReadCloser) Close() error {
	if t == nil || t.closer == nil {
		return nil
	}
	return t.closer.Close()
}

// inspectorCapture carries one in-flight capture across the origin exchange.
type inspectorCapture struct {
	store   *inspector.Store
	pending *inspector.Pending
	binding *connectorprotocol.IngressBinding
	// identity overrides binding generations when the product resource
	// differs from the carrier route (ephemeral tunnel leases).
	identity *CaptureIdentity
}

func (f OriginStreamForwarder) beginCapture(ctx context.Context, route hoststate.TunnelConfigRoute, transport *OriginHTTPTransport) (*inspector.Pending, *inspectorCapture) {
	none := &inspectorCapture{}
	if f.Inspector == nil || route.Protocol != "http" {
		return nil, none
	}
	resourceID := route.ID
	if f.CaptureIdentity.valid() {
		resourceID = f.CaptureIdentity.ResourceID
	}
	pending, err := f.Inspector.TryBegin(resourceID)
	if err != nil {
		return nil, none
	}
	capture := &inspectorCapture{store: f.Inspector, pending: pending}
	if f.CaptureIdentity.valid() {
		claimed := *f.CaptureIdentity
		capture.identity = &claimed
	} else if binding, ok := ctx.Value(ingressBindingKey{}).(connectorprotocol.IngressBinding); ok {
		claimed := binding
		capture.binding = &claimed
	}
	if gens, expiry, ok := f.replayAuthority(ctx, capture); ok {
		f.registerReplay(resourceID, route, transport, gens, expiry)
	}
	return pending, capture
}

// registerReplay publishes the route's current origin as the resource's replay target. It is best effort: a failed
// registration only disables replay for this resource, never the traffic or its capture.
func (f OriginStreamForwarder) registerReplay(resourceID string, route hoststate.TunnelConfigRoute, transport *OriginHTTPTransport, generations [3]uint64, expires time.Time) {
	if f.Registry == nil || transport == nil || route.Protocol != "http" {
		return
	}
	prefix := ""
	if route.PathPrefix != nil {
		prefix = *route.PathPrefix
	}
	_ = f.Registry.Register(resourceID, inspector.ReplayBinding{
		ResourceGeneration: generations[0],
		RouteGeneration:    generations[1],
		TargetGeneration:   generations[2],
		ExpiresAt:          expires,
		PathPrefix:         prefix,
		Available:          func() bool { transport.mu.Lock(); defer transport.mu.Unlock(); return !transport.closed },
		Forward: func(forwardCtx context.Context, method, requestURI string, header http.Header, body []byte) (int, http.Header, []byte, bool, error) {
			return ReplayViaTransport(forwardCtx, transport, route, method, requestURI, header, body)
		},
	})
}

// replayAuthority resolves the current replay generations and expiry: the
// explicit capture identity when set, else the admitted decision binding.
func (f OriginStreamForwarder) replayAuthority(ctx context.Context, capture *inspectorCapture) ([3]uint64, time.Time, bool) {
	if capture != nil && capture.identity != nil {
		return [3]uint64{capture.identity.ResourceGeneration, capture.identity.RouteGeneration, capture.identity.TargetGeneration}, capture.identity.ExpiresAt, true
	}
	if capture == nil || capture.binding == nil {
		return [3]uint64{}, time.Time{}, false
	}
	// The target snapshot lasts only as long as raw capture can be retained.
	// A fresh inspector decision (not the original ingress grant) authorizes
	// every replay; local transport closure separately fences removal.
	expiry := capture.pending.StartedAt.Add(inspector.Retention)
	return [3]uint64{capture.binding.ResourceGeneration, capture.binding.RouteGeneration, capture.binding.TargetGeneration}, expiry, true
}

// replayStreamRead is how much of an event stream a replay waits for.
const replayStreamRead = 5 * time.Second

// ReplayViaTransport sends one deliberate replay request to the same current
// origin through the route's transport and TLS policy. The caller supplies
// only parsed method/target/headers/body; destination and trust policy come
// from the bound route and can never be overridden per request. It is
// exported so ephemeral temporary tunnel forwarding can reuse the exact same replay
// path with its own per-lease transport instead of a per-stream one.
func ReplayViaTransport(ctx context.Context, transport *OriginHTTPTransport, route hoststate.TunnelConfigRoute, method, requestURI string, header http.Header, body []byte) (int, http.Header, []byte, bool, error) {
	if ctx == nil || transport == nil || method == "" || !strings.HasPrefix(requestURI, "/") || int64(len(body)) > inspector.RawMaxBytes {
		return 0, nil, nil, false, ErrOriginRequestInvalid
	}
	target := strings.TrimSpace(requestURI)
	if len(target) > inspector.URLMaxBytes {
		return 0, nil, nil, false, ErrOriginRequestInvalid
	}
	request, err := http.NewRequestWithContext(ctx, method, "http://paperboat-replay.invalid"+target, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, false, ErrOriginRequestInvalid
	}
	request.Header = header.Clone()
	request.Host = header.Get("Host")
	request.Header.Del("Host")
	response, err := transport.RoundTrip(ctx, route, request)
	if err != nil {
		return 0, nil, nil, false, err
	}
	defer response.Body.Close()
	if strings.HasPrefix(strings.ToLower(response.Header.Get("Content-Type")), "text/event-stream") {
		// An event stream may never end: the replay shows its first seconds.
		stop := time.AfterFunc(replayStreamRead, func() { _ = response.Body.Close() })
		defer stop.Stop()
	}
	// The service has answered, so a body cut short is a truncated answer, not a failed replay.
	bounded, err := io.ReadAll(io.LimitReader(response.Body, inspector.BodyMaxBytes+1))
	truncated := err != nil || int64(len(bounded)) > inspector.BodyMaxBytes
	if int64(len(bounded)) > inspector.BodyMaxBytes {
		bounded = bounded[:inspector.BodyMaxBytes]
	}
	return response.StatusCode, response.Header.Clone(), bounded, truncated, nil
}

// finishError records a request the origin never answered, with the same cause the visitor's error page gives. What
// arrived of it is kept: a webhook sent while the service was down can be replayed once it runs.
func (c *inspectorCapture) finishError(request *http.Request, cause error, requestTap, rawTap *inspector.BodyTap, incomplete bool) {
	if c == nil || c.store == nil || c.pending == nil {
		return
	}
	requestBody, requestTruncated := requestTap.Take()
	raw, rawTruncated := rawTap.Take()
	completed := inspector.CompletedCapture{
		Method:           request.Method,
		RawURL:           requestURLString(request),
		RequestHeaders:   request.Header,
		RequestBody:      requestBody,
		RequestTruncated: requestTruncated || incomplete,
		RequestBytes:     requestTap.Total(),
		RawRequest:       raw, RawTruncated: rawTruncated, RequestIncomplete: incomplete,
		ErrorCode:  "origin_" + originHealthCode(originhealth.Classify(cause), cause),
		StartedAt:  c.pending.StartedAt,
		FinishedAt: time.Now().UTC(),
	}
	c.applyGenerations(&completed)
	_, _ = c.store.Finish(c.pending, completed)
}

// finishUpgrade records a WebSocket upgrade without body bytes: streams are
// explicitly unsupported for redacted body display and replay.
func (c *inspectorCapture) finishUpgrade(request *http.Request, response *http.Response) {
	if c == nil || c.store == nil || c.pending == nil {
		return
	}
	completed := inspector.CompletedCapture{
		Method:              request.Method,
		RawURL:              requestURLString(request),
		RequestHeaders:      request.Header,
		ResponseHeaders:     response.Header,
		RequestUnsupported:  true,
		ResponseUnsupported: true,
		ResponseStatus:      response.StatusCode,
		StartedAt:           c.pending.StartedAt,
		RespondedAt:         time.Now().UTC(),
		FinishedAt:          time.Now().UTC(),
	}
	c.applyGenerations(&completed)
	_, _ = c.store.Finish(c.pending, completed)
}

func (c *inspectorCapture) finish(request *http.Request, response *http.Response, respondedAt time.Time, requestTap, responseTap, rawTap *inspector.BodyTap, incomplete, cut bool, writeErr error) {
	if c == nil || c.store == nil || c.pending == nil {
		return
	}
	requestBody, requestTruncated := requestTap.Take()
	responseBody, responseTruncated := responseTap.Take()
	raw, rawTruncated := rawTap.Take()
	completed := inspector.CompletedCapture{
		Method:            request.Method,
		RawURL:            requestURLString(request),
		RequestHeaders:    request.Header,
		ResponseHeaders:   response.Header,
		RequestBody:       requestBody,
		RequestTruncated:  requestTruncated,
		ResponseBody:      responseBody,
		ResponseTruncated: responseTruncated || cut,
		Cut:               cut,
		ResponseStatus:    response.StatusCode,
		StartedAt:         c.pending.StartedAt,
		RespondedAt:       respondedAt,
		FinishedAt:        time.Now().UTC(),
		RequestBytes:      requestTap.Total(),
		ResponseBytes:     responseTap.Total(),
		RawRequest:        raw, RawTruncated: rawTruncated, RequestIncomplete: incomplete,
		RequestUnsupported:  unsupportedInspectorStream(request.Header),
		ResponseUnsupported: unsupportedInspectorStream(response.Header),
	}
	if writeErr != nil {
		completed.ErrorCode = "forwarding_failed"
	}
	c.applyGenerations(&completed)
	_, _ = c.store.Finish(c.pending, completed)
}

// applyGenerations stamps the record with the product resource generations:
// the explicit capture identity when set, else the admitted binding.
func unsupportedInspectorStream(header http.Header) bool {
	return strings.HasPrefix(strings.ToLower(header.Get("Content-Type")), "application/grpc")
}

func (c *inspectorCapture) applyGenerations(completed *inspector.CompletedCapture) {
	if c == nil || completed == nil {
		return
	}
	if c.identity != nil {
		completed.ResourceGeneration = c.identity.ResourceGeneration
		completed.RouteGeneration = c.identity.RouteGeneration
		completed.TargetGeneration = c.identity.TargetGeneration
		return
	}
	applyBindingGenerations(completed, c.binding)
}

func applyBindingGenerations(completed *inspector.CompletedCapture, binding *connectorprotocol.IngressBinding) {
	if completed == nil || binding == nil {
		return
	}
	completed.ResourceGeneration = binding.ResourceGeneration
	completed.RouteGeneration = binding.RouteGeneration
	completed.TargetGeneration = binding.TargetGeneration
}

func requestURLString(request *http.Request) string {
	if request == nil || request.URL == nil {
		return ""
	}
	url := *request.URL
	if url.Host == "" {
		url.Host = request.Host
	}
	if url.Scheme == "" {
		url.Scheme = "http"
	}
	return url.String()
}

// buildRawRequest assembles the exact raw request prefix for future replay,
// capped at the v1 raw budget. It uses original unsanitized bytes and is
// stored separately, never returned by ordinary list/detail reads.
func buildRawRequest(request *http.Request, body []byte) []byte {
	if request == nil {
		return nil
	}
	var raw bytes.Buffer
	method := request.Method
	if method == "" {
		method = "GET"
	}
	target := request.URL.RequestURI()
	if target == "" {
		target = "/"
	}
	raw.WriteString(method + " " + target + " HTTP/1.1\r\n")
	if request.Host != "" {
		raw.WriteString("Host: " + request.Host + "\r\n")
	}
	for name, values := range request.Header {
		for _, value := range values {
			line := name + ": " + value + "\r\n"
			if int64(raw.Len()+len(line)) > inspector.RawMaxBytes {
				break
			}
			raw.WriteString(line)
		}
	}
	raw.WriteString("\r\n")
	remaining := int(inspector.RawMaxBytes) - raw.Len()
	if remaining > 0 && len(body) > 0 {
		if len(body) > remaining {
			raw.Write(body[:remaining])
		} else {
			raw.Write(body)
		}
	}
	return raw.Bytes()
}

// writeOriginFailure answers a request whose origin failed before any response byte with a 502 naming
// the cause, instead of closing the stream and leaving the edge to guess. The original error is kept.
func writeOriginFailure(stream io.Writer, err error) error {
	return WriteOriginFailure(stream, err)
}

// WriteOriginFailure is writeOriginFailure for other forwarders of HTTP origins (the temporary tunnel data carrier).
func WriteOriginFailure(stream io.Writer, err error) error {
	code := originHealthCode(originhealth.Classify(err), err)
	_, _ = io.WriteString(stream, "HTTP/1.1 502 Bad Gateway\r\n"+connectorprotocol.OriginFailureHeader+": "+code+"\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
	return err
}

func writeOriginResponse(ctx context.Context, stream io.ReadWriteCloser, reader *bufio.Reader, request *http.Request, response *http.Response) error {
	if response.StatusCode == http.StatusSwitchingProtocols {
		upgraded, ok := response.Body.(io.ReadWriteCloser)
		if !ok || !validWebSocketUpgrade(request) || !headerHasToken(response.Header, "Connection", "upgrade") || !strings.EqualFold(response.Header.Get("Upgrade"), "websocket") {
			return ErrOriginRequestInvalid
		}
		headers := *response
		headers.Body = nil
		headers.ContentLength = 0
		if err := headers.Write(stream); err != nil {
			return err
		}
		if idle, ok := stream.(interface{ extendIdle(time.Duration) }); ok {
			idle.extendIdle(upgradedStreamIdle)
		}
		return bridgeOriginUpgrade(ctx, stream, reader, upgraded)
	}
	if response.ProtoMajor == 2 && response.ContentLength < 0 && len(response.TransferEncoding) == 0 {
		// An HTTP/2 origin streams without a length. Write would end such an answer by closing the stream, with no room
		// for trailers: chunked encoding keeps the stream open for them, and the trailers (grpc-status), announced or not,
		// are filled into this map when the origin's body ends (Write takes the map it holds when it starts).
		response.TransferEncoding = []string{"chunked"}
		if response.Trailer == nil {
			response.Trailer = http.Header{}
		}
	}
	return response.Write(stream)
}

func bridgeOriginUpgrade(ctx context.Context, stream io.ReadWriteCloser, client io.Reader, origin io.ReadWriteCloser) error {
	results := make(chan error, 2)
	go func() { defer safego.Report(); _, err := io.Copy(origin, client); results <- err }()
	go func() { defer safego.Report(); _, err := io.Copy(stream, origin); results <- err }()
	first := <-results
	_ = origin.Close()
	_ = stream.Close()
	second := <-results
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.Join(first, second)
}

func (r *RunningOriginStreams) Close(ctx context.Context) error {
	if r == nil || ctx == nil {
		return ErrInvalidConfig
	}
	r.once.Do(r.cancel)
	if r.transport != nil {
		r.transport.CloseIdleConnections()
	}
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type originHeaderReader struct {
	reader    io.Reader
	remaining int
	complete  bool
	window    [4]byte
	seen      int
}

func (r *originHeaderReader) Read(payload []byte) (int, error) {
	if r.complete {
		return r.reader.Read(payload)
	}
	if r.remaining <= 0 {
		return 0, ErrOriginRequestInvalid
	}
	if len(payload) > r.remaining {
		payload = payload[:r.remaining]
	}
	n, err := r.reader.Read(payload)
	r.remaining -= n
	for _, value := range payload[:n] {
		if r.seen < len(r.window) {
			r.window[r.seen] = value
			r.seen++
		} else {
			copy(r.window[:], r.window[1:])
			r.window[len(r.window)-1] = value
		}
		if r.seen >= len(r.window) && r.window == [4]byte{'\r', '\n', '\r', '\n'} {
			r.complete = true
			break
		}
	}
	return n, err
}

// Diagnostics contain only fixed stages and typed categories. Request headers,
// origins, credentials and the original error text never enter the log.
// originDiagnosticLogger writes to the process's own log, so these lines are kept with the other diagnostics.
// Every line logged with a stream's context names that visitor request's support reference.
var originDiagnosticLogger = slog.New(supportReferenceHandler{processLogHandler{}})

// processLogHandler is the default logger's handler at the time of each record.
type processLogHandler struct{}

func (processLogHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return slog.Default().Handler().Enabled(ctx, level)
}
func (processLogHandler) Handle(ctx context.Context, record slog.Record) error {
	return slog.Default().Handler().Handle(ctx, record)
}
func (processLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return slog.Default().Handler().WithAttrs(attrs)
}
func (processLogHandler) WithGroup(name string) slog.Handler {
	return slog.Default().Handler().WithGroup(name)
}

// supportReferenceHandler adds the context's support reference (validated, so never visitor text) to each record.
type supportReferenceHandler struct{ slog.Handler }

func (h supportReferenceHandler) Handle(ctx context.Context, record slog.Record) error {
	if reference := supportref.FromContext(ctx); reference != "" {
		record = record.Clone()
		record.AddAttrs(slog.String("support_reference", reference))
	}
	return h.Handler.Handle(ctx, record)
}

func (h supportReferenceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return supportReferenceHandler{h.Handler.WithAttrs(attrs)}
}

func (h supportReferenceHandler) WithGroup(name string) slog.Handler {
	return supportReferenceHandler{h.Handler.WithGroup(name)}
}

// logOriginStreamFailure reports a failed stage. Inside a served stream it only records the stage: the stream's end
// writes the line. Outside one (the accept loop) it writes it now.
func logOriginStreamFailure(ctx context.Context, stage string, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	if end, ok := ctx.Value(originStreamEndKey{}).(*originStreamEnd); ok {
		end.record(stage, err)
		return
	}
	originDiagnosticLogger.WarnContext(ctx, "durable origin forwarding failed", "stage", stage, "code", originFailureCode(err))
}

// refuseOriginStream writes the line of a stream refused before it is served.
func refuseOriginStream(ctx context.Context, open connectorprotocol.StreamOpen, stage string) {
	_, end := beginOriginStream(ctx, open.RouteID, open.Kind, open.RequestID)
	cause := error(connectorprotocol.ErrIngressDenied)
	if stage == "route_binding" {
		cause = ErrInvalidConfig
	}
	if stage == "target_blocked" {
		cause = ErrOriginBlocked
	}
	end.record(stage, cause)
	end.finish(ctx, stage, nil)
}
