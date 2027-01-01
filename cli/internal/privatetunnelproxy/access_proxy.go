// Package privatetunnelproxy is the local proxy that takes a browser to private tunnels without reading its traffic.
package privatetunnelproxy

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"golang.org/x/net/idna"
	"golang.org/x/net/netutil"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	AccessMatchExact            = "exact"
	AccessMatchManagedExact     = "managed_exact"
	AccessMatchOneLabelWildcard = "one_label_wildcard"

	defaultAccessMaximumConnections = 128
	defaultAccessHeaderTimeout      = 10 * time.Second
	defaultAccessIdleTimeout        = 2 * time.Minute
	defaultAccessOpenTimeout        = 15 * time.Second
	maximumAccessHeaderBytes        = 32 << 10
	maximumLANPACBytes              = 24 << 10
	maximumPACBytes                 = 32 << 10 // what macOS's guard takes, in all
)

var (
	ErrAccessProxyInvalid           = errors.New("invalid private access proxy configuration")
	ErrAccessAuthentication         = errors.New("Paperboat authentication is required")
	ErrAccessForbidden              = errors.New("Paperboat private access is not allowed")
	ErrAccessTemporarilyUnavailable = errors.New("Paperboat private access is temporarily unavailable")

	// errAccessPort: private temporary tunnels are served on port 443 only.
	errAccessPort = errors.New("this name is served on port 443 only")
)

// AccessRoute is safe local routing metadata. A snapshot contains only routes
// that the current machine session may attempt. Open still reauthorizes the
// concrete host so a cached PAC response cannot grant access after revocation.
type AccessRoute struct {
	MatchType      string
	Hostname       string
	WildcardSuffix string
}

// AccessSource is owned by stable hostd. Snapshot drives only the narrow PAC
// selection. Open must check the current renewable machine session and open a
// fresh authenticated, route-bound carrier stream for the concrete hostname.
type AccessSource interface {
	Snapshot(context.Context) ([]AccessRoute, error)
	Open(context.Context, string) (io.ReadWriteCloser, error)
}

type AccessProxyConfig struct {
	ListenPort uint16
	// AddressFile, when set and ListenPort is 0, records the address and keeps the port across restarts.
	AddressFile string
	Source      AccessSource
	// LAN, when set, routes published LAN services, subnets and the exit node through this same proxy and PAC.
	LAN LANSource
	// Switch, when set, ends what the program at the client end of a PAC request has open straight to the internet; direct
	// are hosts whose connections stay. It is called for each program that reads the PAC after an exit node was turned on.
	Switch             func(ctx context.Context, client, server netip.AddrPort, direct []string) error
	MaximumConnections int
	gate               *peerGate // tests inject a fake owner lookup
	HeaderTimeout      time.Duration
	IdleTimeout        time.Duration
	OpenTimeout        time.Duration
}

// AccessProxy is a literal-loopback HTTP CONNECT and SOCKS5 proxy (one port) and PAC endpoint. It
// never terminates browser TLS and never reads browser cookies or credentials.
type AccessProxy struct {
	ProxyAddress string
	PACURL       string

	listener   net.Listener
	server     *http.Server
	source     AccessSource
	lan        LANSource
	lanFailing bool            // guarded by mu: one report per LAN route failure streak
	lanKnown   lanroute.Routes // guarded by mu: the daemon's last answer
	exitFile   string          // its exit rule, kept for the next start
	exitKept   string          // guarded by mu: the rule in exitFile
	openWait   time.Duration
	dialDirect func(ctx context.Context, network, address string) (net.Conn, error) // tests replace it
	runContext context.Context
	cancel     context.CancelFunc
	done       chan error

	snapshotGate chan struct{}
	gate         *peerGate
	pacMu        sync.RWMutex
	pacBodies    map[string][]byte
	pacRoutes    []AccessRoute // guarded by pacMu: the last list read, and the exit rule published with it
	pacExit      string
	pacExitNode  string
	pacDirect    []string  // the hosts that stay direct beside that exit node
	pacSwitched  time.Time // when an exit node was turned on
	pacPublished bool      // publishPAC has run before
	endDirect    func(ctx context.Context, client, server netip.AddrPort, direct []string) error
	mu           sync.Mutex
	active       map[io.Closer]string // with the exit node of a stream through one, else ""
	once         sync.Once
}

type accessRequestFailureOwner struct {
	ctx  context.Context
	mu   sync.Mutex
	err  error
	once sync.Once
}

func newAccessRequestFailureOwner(ctx context.Context) *accessRequestFailureOwner {
	if ctx == nil {
		ctx = context.Background()
	}
	if supportref.FromContext(ctx) == "" {
		ctx = supportref.WithContext(ctx, supportref.New())
	}
	return &accessRequestFailureOwner{ctx: ctx}
}

func (o *accessRequestFailureOwner) fail(err error) {
	if o == nil || err == nil {
		return
	}
	o.mu.Lock()
	o.err = errors.Join(o.err, err)
	o.mu.Unlock()
}

func (o *accessRequestFailureOwner) writeFailure(writer http.ResponseWriter, responseStatus int, err error) {
	o.fail(err)
	reference := ""
	if err != nil && !quietAccessFailure(err) {
		reference = supportref.FromContext(o.ctx)
	}
	message := ""
	var answer *lanAnswer
	if errors.As(err, &answer) {
		message = "Paperboat: " + answer.message + "\n"
	}
	if writeErr := writeAccessProxyMessage(writer, responseStatus, reference, message); writeErr != nil {
		o.fail(writeErr)
	}
}

func (o *accessRequestFailureOwner) finish() {
	if o == nil {
		return
	}
	o.once.Do(func() {
		o.mu.Lock()
		err := o.err
		o.mu.Unlock()
		if err != nil && !quietAccessFailure(err) {
			observePrivateAccessAttempt(o.ctx, err)
		}
	})
}

func quietAccessFailure(err error) bool {
	return onlyAccessLeavesMatch(err, func(current error) bool {
		if current == ErrAccessAuthentication || current == ErrAccessForbidden || current == errAccessPort || current == errLANNotAnswering || current == context.Canceled || current == io.EOF || current == io.ErrClosedPipe || current == net.ErrClosed {
			return true
		}
		remote, ok := current.(interface{ GRPCStatus() *status.Status })
		return ok && remote.GRPCStatus() != nil && remote.GRPCStatus().Code() == codes.Canceled
	})
}

// StartAccessProxy starts one hostd-owned proxy. The PAC URL and proxy address
// are safe to publish locally; neither is an access credential.
func StartAccessProxy(ctx context.Context, config AccessProxyConfig) (*AccessProxy, error) {
	if config.MaximumConnections == 0 {
		config.MaximumConnections = defaultAccessMaximumConnections
	}
	if config.HeaderTimeout == 0 {
		config.HeaderTimeout = defaultAccessHeaderTimeout
	}
	if config.IdleTimeout == 0 {
		config.IdleTimeout = defaultAccessIdleTimeout
	}
	if config.OpenTimeout == 0 {
		config.OpenTimeout = defaultAccessOpenTimeout
	}
	if ctx == nil || config.Source == nil || config.MaximumConnections < 1 || config.MaximumConnections > 4096 || config.HeaderTimeout <= 0 || config.HeaderTimeout > time.Minute || config.IdleTimeout <= 0 || config.IdleTimeout > time.Hour || config.OpenTimeout <= 0 || config.OpenTimeout > time.Minute {
		return nil, ErrAccessProxyInvalid
	}
	listener, err := listenAccess(ctx, config.ListenPort, config.AddressFile)
	if err != nil {
		return nil, err
	}
	runContext, cancel := context.WithCancel(ctx)
	proxy := &AccessProxy{
		listener: listener, source: config.Source, lan: config.LAN, endDirect: config.Switch,
		openWait: config.OpenTimeout, dialDirect: (&net.Dialer{}).DialContext, runContext: runContext, cancel: cancel, done: make(chan error, 1),
		active: make(map[io.Closer]string), snapshotGate: make(chan struct{}, 1),
	}
	if proxy.gate = config.gate; proxy.gate == nil {
		proxy.gate = newPeerGate()
		proxy.gate.guard = runtime.GOOS == "darwin"
	}
	if config.LAN != nil && config.AddressFile != "" {
		proxy.exitFile = exitRulePath(config.AddressFile)
		proxy.exitKept = readExitRule(proxy.exitFile)
		proxy.lanKnown.Exit = proxy.exitKept
	}
	address := listener.Addr().String()
	proxy.ProxyAddress = address
	proxy.PACURL = "http://" + address + "/proxy.pac"
	proxy.server = &http.Server{
		Handler:           httpaccess.Wrap(httpaccess.Options{Server: "private_access_proxy", FailuresOnly: true}, proxy),
		ReadHeaderTimeout: config.HeaderTimeout,
		IdleTimeout:       config.IdleTimeout,
		MaxHeaderBytes:    maximumAccessHeaderBytes,
	}
	split := newProtocolListener(netutil.LimitListener(newOwnerListener(listener, proxy.gate), config.MaximumConnections), proxy, config.HeaderTimeout)
	proxy.listener = split
	go func() {
		defer safego.Report()
		err := proxy.server.Serve(split)
		if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
			err = nil
		}
		proxy.done <- err
		close(proxy.done)
	}()
	go func() {
		<-runContext.Done()
		_ = proxy.Close()
	}()
	return proxy, nil
}

func (p *AccessProxy) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	if p == nil || p.source == nil || request == nil || request.URL == nil {
		writeAccessProxyError(writer, http.StatusServiceUnavailable)
		return
	}
	servesPAC := request.Method == http.MethodGet && !request.URL.IsAbs() && (request.URL.Path == "/proxy.pac" || strings.HasPrefix(request.URL.Path, "/proxy-"))
	forwards := request.Method != http.MethodConnect && request.URL.IsAbs() && p.lan != nil
	if request.Method != http.MethodConnect && !servesPAC && !forwards {
		writer.Header().Set("Allow", http.MethodConnect+", "+http.MethodGet)
		_ = writeAccessProxyError(writer, http.StatusMethodNotAllowed)
		return
	}
	owner := newAccessRequestFailureOwner(request.Context())
	request = request.WithContext(owner.ctx)
	handedOff := false
	defer func() {
		if !handedOff {
			owner.finish()
		}
	}()
	if servesPAC {
		p.servePAC(writer, request, owner)
		return
	}
	if forwards {
		p.serveForward(writer, request, owner)
		return
	}
	handedOff = p.serveConnect(writer, request, owner)
}

func (p *AccessProxy) servePAC(writer http.ResponseWriter, request *http.Request, owner *accessRequestFailureOwner) {
	if request.URL.RawQuery != "" || request.Header.Get("Authorization") != "" || request.Header.Get("Proxy-Authorization") != "" || request.Header.Get("Cookie") != "" {
		_ = writeAccessProxyError(writer, http.StatusBadRequest)
		return
	}
	if request.URL.Path != "/proxy.pac" {
		p.pacMu.RLock()
		payload, ok := p.pacBodies[request.URL.Path]
		p.pacMu.RUnlock()
		if !ok {
			_ = writeAccessProxyError(writer, http.StatusNotFound)
			return
		}
		p.switchReader(request) // first: on macOS this reader hands the PAC on to the guard, which must know by then
		if err := writePAC(writer, payload); err != nil {
			owner.fail(err)
		}
		return
	}
	routes, err := p.snapshot(request.Context())
	if err != nil {
		owner.writeFailure(writer, accessHTTPStatus(err), err)
		return
	}
	normalized, err := normalizeAccessRoutes(routes)
	if err != nil {
		owner.writeFailure(writer, http.StatusServiceUnavailable, err)
		return
	}
	payload, err := renderPAC(p.ProxyAddress, normalized, p.lanRoutes(request.Context()))
	if err != nil {
		owner.writeFailure(writer, http.StatusServiceUnavailable, err)
		return
	}
	if err := writePAC(writer, payload); err != nil {
		owner.fail(err)
	}
}

// switchWindow is how long after an exit node was turned on the programs that read the PAC are switched: a browser that is
// open reads it at once, or with its next request.
const switchWindow = 30 * time.Second

// switchReader has the older connections of a program that reads the PAC of an exit node turned on ended, shortly after it
// has the answer. The request's connection is how the program is found.
func (p *AccessProxy) switchReader(request *http.Request) {
	p.pacMu.RLock()
	due, direct := p.pacExitNode != "" && time.Since(p.pacSwitched) < switchWindow, p.pacDirect
	p.pacMu.RUnlock()
	if p.endDirect == nil || !due {
		return
	}
	client, clientErr := netip.ParseAddrPort(request.RemoteAddr)
	server, serverErr := netip.ParseAddrPort(p.ProxyAddress)
	if errors.Join(clientErr, serverErr) != nil {
		return
	}
	ctx, cancel := context.WithTimeout(p.runContext, switchTimeout)
	defer cancel()
	if err := p.endDirect(ctx, client, server, direct); err != nil && p.runContext.Err() == nil {
		slog.Warn("connections a program had open before the exit node was turned on stay direct until it closes them", "error", err)
	}
}

const switchTimeout = 3 * time.Second // the PAC waits for it

func (p *AccessProxy) serveConnect(writer http.ResponseWriter, request *http.Request, owner *accessRequestFailureOwner) bool {
	if request.Header.Get("Authorization") != "" || request.Header.Get("Proxy-Authorization") != "" || request.Header.Get("Cookie") != "" {
		_ = writeAccessProxyError(writer, http.StatusBadRequest)
		return false
	}
	host, port, err := normalizeLANAuthority(request.Host)
	if err != nil || request.URL.User != nil {
		_ = writeAccessProxyError(writer, http.StatusBadRequest)
		return false
	}
	remote, cancel, err := p.openRoute(request.Context(), host, port, p.openForBrowser)
	if err != nil {
		owner.writeFailure(writer, accessHTTPStatus(err), err)
		return false
	}
	handedOff := false
	defer func() {
		if !handedOff {
			cancel(context.Canceled)
		}
	}()
	hijacker, ok := writer.(http.Hijacker)
	if !ok {
		err = errors.Join(errors.New("CONNECT response writer cannot hijack"), remote.Close())
		owner.writeFailure(writer, http.StatusServiceUnavailable, err)
		return false
	}
	local, buffered, err := hijacker.Hijack()
	if err != nil {
		err = errors.Join(err, remote.Close())
		owner.writeFailure(writer, http.StatusServiceUnavailable, err)
		return false
	}
	if err := writeConnectEstablished(buffered); err != nil {
		owner.fail(errors.Join(err, local.Close(), remote.Close()))
		return false
	}
	handedOff = true
	p.track(local, true)
	go p.relay(owner, cancel, local, remote)
	return true
}

// openRoute decides and opens host:port for CONNECT and SOCKS5 alike. Tunnel hosts keep their rule: port 443 only, by
// name. Any other host goes to open (openLAN or openForBrowser), which decides it on any port. The stream lives
// until the caller calls the returned cancel or the proxy stops; ctx and the open bound only limit the opening.
func (p *AccessProxy) openRoute(ctx context.Context, host string, port uint16, open func(context.Context, string, uint16) (io.ReadWriteCloser, error)) (io.ReadWriteCloser, context.CancelCauseFunc, error) {
	leased, err := p.leaseHost(ctx, host)
	switch {
	case err != nil:
		return nil, nil, err
	case leased && port != 443, !leased && p.lan == nil && port != 443:
		return nil, nil, errAccessPort
	case !leased && p.lan == nil:
		return nil, nil, ErrAccessForbidden
	}
	connection, cancel := context.WithCancelCause(p.runContext)
	stopRequest := context.AfterFunc(ctx, func() { cancel(context.Cause(ctx)) })
	openingTimer := time.AfterFunc(p.openWait, func() { cancel(context.DeadlineExceeded) })
	var remote io.ReadWriteCloser
	if leased {
		remote, err = p.source.Open(connection, host)
	} else {
		remote, err = open(connection, host, port)
	}
	if !openingTimer.Stop() {
		cancel(context.DeadlineExceeded)
		err = errors.Join(err, context.DeadlineExceeded)
	}
	if !stopRequest() {
		cancel(context.Cause(ctx))
	}
	if err == nil {
		err = context.Cause(connection)
	}
	if remote == nil && err == nil {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		if remote != nil {
			err = errors.Join(err, remote.Close())
		}
		cancel(context.Canceled)
		return nil, nil, err
	}
	return remote, cancel, nil
}

// relay copies between an accepted, tracked connection and its opened stream until both ends are done.
func (p *AccessProxy) relay(owner *accessRequestFailureOwner, cancel context.CancelCauseFunc, local net.Conn, remote io.ReadWriteCloser) {
	defer safego.Report()
	defer owner.finish()
	defer cancel(context.Canceled)
	p.track(remote, true)
	p.trackExit(local, remote)
	copyErr := copyBoth(local, remote)
	p.track(local, false)
	p.track(remote, false)
	owner.fail(errors.Join(copyErr, local.Close(), remote.Close()))
}

func writeConnectEstablished(writer *bufio.ReadWriter) error {
	if _, err := writer.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return err
	}
	return writer.Flush()
}

func (p *AccessProxy) track(closer io.Closer, add bool) {
	p.mu.Lock()
	if add {
		if p.runContext.Err() != nil {
			p.mu.Unlock()
			_ = closer.Close()
			return
		}
		p.active[closer] = ""
	} else {
		delete(p.active, closer)
	}
	p.mu.Unlock()
}

// trackExit notes, for both ends of a stream, the exit node it goes through (localapi and lanroute name it).
func (p *AccessProxy) trackExit(local, remote io.Closer) {
	through, ok := remote.(interface{ ExitNode() string })
	if !ok || through.ExitNode() == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, end := range []io.Closer{local, remote} {
		if _, open := p.active[end]; open {
			p.active[end] = through.ExitNode()
		}
	}
}

// endOtherExits ends the streams through every exit node but current, the daemon's choice: programs connect again on the way
// that is chosen now.
func (p *AccessProxy) endOtherExits(current string) {
	var old []io.Closer
	p.mu.Lock()
	for closer, node := range p.active {
		if node != "" && node != current && !(node == directNode && current == "") {
			old = append(old, closer)
		}
	}
	p.mu.Unlock()
	for _, closer := range old {
		_ = closer.Close() // relay reports its own failures
	}
}

func (p *AccessProxy) Wait() error {
	if p == nil || p.done == nil {
		return ErrAccessProxyInvalid
	}
	return <-p.done
}

// StopAccepting gives the port up to the hostd that takes over; running streams go on until Close.
func (p *AccessProxy) StopAccepting() error { return p.listener.Close() }

func (p *AccessProxy) Close() error {
	if p == nil {
		return nil
	}
	var result error
	p.once.Do(func() {
		p.cancel()
		shutdownContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := p.server.Shutdown(shutdownContext); err != nil && !errors.Is(err, net.ErrClosed) {
			result = errors.Join(result, err)
		}
		cancel()
		if err := p.listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			result = errors.Join(result, err)
		}
		p.mu.Lock()
		active := make([]io.Closer, 0, len(p.active))
		for closer := range p.active {
			active = append(active, closer)
		}
		p.mu.Unlock()
		for _, closer := range active {
			if err := closer.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				result = errors.Join(result, err)
			}
		}
	})
	return result
}

func normalizeAccessRoutes(routes []AccessRoute) ([]AccessRoute, error) {
	result := make([]AccessRoute, 0, len(routes))
	seen := make(map[string]struct{}, len(routes))
	for _, route := range routes {
		matchType := strings.ToLower(strings.TrimSpace(route.MatchType))
		if matchType == "" {
			matchType = AccessMatchExact
		}
		normalized := AccessRoute{MatchType: matchType}
		switch matchType {
		case AccessMatchExact, AccessMatchManagedExact:
			host, err := normalizeAccessHost(route.Hostname)
			if err != nil || route.WildcardSuffix != "" {
				return nil, ErrAccessProxyInvalid
			}
			normalized.Hostname = host
		case AccessMatchOneLabelWildcard:
			suffix := route.WildcardSuffix
			if suffix == "" && strings.HasPrefix(route.Hostname, "*.") {
				suffix = strings.TrimPrefix(route.Hostname, "*.")
			}
			host, err := normalizeAccessHost(suffix)
			if err != nil || !strings.Contains(host, ".") {
				return nil, ErrAccessProxyInvalid
			}
			normalized.WildcardSuffix = host
		default:
			return nil, ErrAccessProxyInvalid
		}
		key := normalized.Hostname
		if normalized.MatchType == AccessMatchOneLabelWildcard {
			key = "*." + normalized.WildcardSuffix
		}
		if _, exists := seen[key]; exists {
			return nil, ErrAccessProxyInvalid
		}
		seen[key] = struct{}{}
		result = append(result, normalized)
	}
	sort.Slice(result, func(left, right int) bool {
		leftKey := result[left].MatchType + "\x00" + result[left].Hostname + result[left].WildcardSuffix
		rightKey := result[right].MatchType + "\x00" + result[right].Hostname + result[right].WildcardSuffix
		return leftKey < rightKey
	})
	return result, nil
}

func normalizeAccessHost(value string) (string, error) {
	if strings.TrimSpace(value) != value || value == "" || strings.ContainsAny(value, "\r\n\x00 /?#:*") || net.ParseIP(value) != nil {
		return "", ErrAccessProxyInvalid
	}
	value = strings.TrimSuffix(value, ".")
	ascii, err := idna.Lookup.ToASCII(value)
	if err != nil || ascii == "" || len(ascii) > 253 || strings.Contains(ascii, "..") {
		return "", ErrAccessProxyInvalid
	}
	for _, label := range strings.Split(ascii, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", ErrAccessProxyInvalid
		}
	}
	return strings.ToLower(ascii), nil
}

func accessHostAllowed(host string, routes []AccessRoute) bool {
	for _, route := range routes {
		switch route.MatchType {
		case AccessMatchExact, AccessMatchManagedExact:
			if host == route.Hostname {
				return true
			}
		case AccessMatchOneLabelWildcard:
			if strings.HasSuffix(host, "."+route.WildcardSuffix) {
				prefix := strings.TrimSuffix(host, "."+route.WildcardSuffix)
				if prefix != "" && !strings.Contains(prefix, ".") {
					return true
				}
			}
		}
	}
	return false
}

func renderPAC(proxyAddress string, routes []AccessRoute, lan lanroute.Routes) ([]byte, error) {
	encodedProxy, err := json.Marshal("PROXY " + proxyAddress)
	if err != nil {
		return nil, err
	}
	var builder strings.Builder
	builder.WriteString("function FindProxyForURL(url, host) {\n")
	builder.WriteString("  host = host.toLowerCase().replace(/\\.$/, '').replace(/^\\[|\\]$/g, '');\n")
	fmt.Fprintf(&builder, "  var proxy = %s;\n", encodedProxy)
	const trailer = "  return 'DIRECT';\n}\n"
	header := builder.Len()
	for _, route := range routes {
		switch route.MatchType {
		case AccessMatchExact, AccessMatchManagedExact:
			encodedHost, _ := json.Marshal(route.Hostname)
			fmt.Fprintf(&builder, "  if (host === %s) return %s;\n", encodedHost, encodedProxy)
		case AccessMatchOneLabelWildcard:
			encodedSuffix, _ := json.Marshal(route.WildcardSuffix)
			fmt.Fprintf(&builder, "  if (dnsDomainIs(host, '.' + %s) && dnsDomainLevels(host) === dnsDomainLevels(%s) + 1) return %s;\n", encodedSuffix, encodedSuffix, encodedProxy)
		}
		if builder.Len()+len(trailer) > connectorprotocol.MaximumSnapshotBytes {
			return nil, ErrAccessProxyInvalid
		}
	}
	exit := lan.Exit
	if len(exit) > maximumLANPACBytes {
		exit = everythingToProxy
	}
	leases := builder.String()
	if exit != "" && len(leases)+len(exit)+len(trailer) > maximumPACBytes {
		leases = leases[:header] // the exit rule sends their names to the proxy too
	}
	return []byte(leases + exit + trailer), nil
}

func accessHTTPStatus(err error) int {
	switch {
	case onlyAccessCause(err, errAccessPort):
		return http.StatusBadRequest
	case onlyAccessCause(err, errLANNotAnswering):
		return http.StatusBadGateway
	case onlyAccessCause(err, ErrAccessAuthentication):
		return http.StatusUnauthorized
	case onlyAccessCause(err, ErrAccessForbidden):
		return http.StatusForbidden
	default:
		return http.StatusServiceUnavailable
	}
}

func onlyAccessCause(err, expected error) bool {
	if expected == nil {
		return false
	}
	return onlyAccessLeavesMatch(err, func(current error) bool { return current == expected })
}

func onlyAccessLeavesMatch(err error, matches func(error) bool) (matched bool) {
	defer func() {
		if recover() != nil {
			matched = false
		}
	}()
	if err == nil || matches == nil {
		return false
	}
	pending := []error{err}
	for visited := 0; len(pending) > 0; visited++ {
		if visited >= 16 {
			return false
		}
		current := pending[0]
		pending = pending[1:]
		if current == nil {
			return false
		}
		value := reflect.ValueOf(current)
		if value.Kind() == reflect.Pointer && value.IsNil() {
			return false
		}
		switch wrapped := current.(type) {
		case interface{ Unwrap() []error }:
			children := wrapped.Unwrap()
			if len(children) == 0 || len(children)+len(pending) > 15-visited {
				return false
			}
			pending = append(pending, children...)
		case interface{ Unwrap() error }:
			child := wrapped.Unwrap()
			if child == nil || len(pending)+1 > 15-visited {
				return false
			}
			pending = append(pending, child)
		default:
			if !matches(current) {
				return false
			}
			matched = true
		}
	}
	return matched
}

func writeAccessProxyError(writer http.ResponseWriter, status int) error {
	return writeAccessProxyErrorWithReference(writer, status, "")
}

func writeAccessProxyErrorWithReference(writer http.ResponseWriter, status int, reference string) error {
	return writeAccessProxyMessage(writer, status, reference, "")
}

// writeAccessProxyMessage writes the status's standard text, or message when one is given.
func writeAccessProxyMessage(writer http.ResponseWriter, status int, reference, override string) error {
	message := "Paperboat private access is unavailable.\n"
	switch status {
	case http.StatusUnauthorized:
		message = "Paperboat authentication is required.\n"
	case http.StatusForbidden:
		message = "Paperboat private access is not allowed.\n"
	case http.StatusBadRequest:
		message = "Invalid proxy request.\n"
	case http.StatusMethodNotAllowed:
		message = "Proxy method is not allowed.\n"
	}
	if override != "" {
		message = override
	}
	if supportref.Valid(reference) {
		writer.Header().Set(supportref.Header, reference)
		message = strings.TrimSuffix(message, "\n") + "\nSupport reference: " + reference + "\n"
	}
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	writer.Header().Set("X-Content-Type-Options", "nosniff")
	writer.WriteHeader(status)
	_, err := io.WriteString(writer, message)
	return err
}

// snapshot serializes route discovery across PAC requests, admission and monitoring.
func (p *AccessProxy) snapshot(ctx context.Context) ([]AccessRoute, error) {
	select {
	case p.snapshotGate <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-p.snapshotGate }()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return p.source.Snapshot(ctx)
}

func (p *AccessProxy) readRoutes(ctx context.Context) lanroute.Routes {
	reading, done := context.WithTimeout(ctx, publishReadTimeout)
	defer done()
	return p.lanRoutes(reading)
}

// exitChanged reports whether the exit node or its rule is another one than the published PAC has.
func (p *AccessProxy) exitChanged(routes lanroute.Routes) bool {
	p.pacMu.RLock()
	defer p.pacMu.RUnlock()
	return routes.Exit != p.pacExit || routes.ExitNode != p.pacExitNode
}

// publishedExit is the exit node of the published PAC, "" for none.
func (p *AccessProxy) publishedExit() string {
	p.pacMu.RLock()
	defer p.pacMu.RUnlock()
	return p.pacExitNode
}

// publishReadTimeout bounds each of the two reads of publishPAC, whose callers give it 15 s.
const publishReadTimeout = 5 * time.Second

// publishPAC retains the installed and candidate revisions for refresh rollback.
// Its digest covers only sorted routing tuples, never authority or expiration.
func (p *AccessProxy) publishPAC(ctx context.Context, installed string) (string, error) {
	lan := p.readRoutes(ctx)
	// A list that hangs must not use up the caller's time: the exit rule is published without it (below).
	listing, cancel := context.WithTimeout(ctx, publishReadTimeout)
	routes, err := p.snapshot(listing)
	cancel()
	p.pacMu.RLock()
	unchanged := lan.Exit == p.pacExit && lan.ExitNode == p.pacExitNode && (installed != "" || lan.Exit == "")
	if err != nil {
		routes = p.pacRoutes
	}
	p.pacMu.RUnlock()
	if err != nil && (unchanged || ctx.Err() != nil) {
		return "", err
	}
	// An exit node chosen or turned off takes effect at once, also while the tunnel list cannot be read: browsers would go
	// direct until it can. The last list stands in, and a tunnel host is refused meanwhile (openRoute).
	normalized, err := normalizeAccessRoutes(routes)
	if err != nil {
		return "", err
	}
	payload, err := renderPAC(p.ProxyAddress, normalized, lan)
	if err != nil {
		return "", err
	}
	// The LAN table is in the digest, so an exit switch or a network change republishes.
	tuples, err := json.Marshal(struct {
		Routes []AccessRoute
		LAN    lanroute.Routes
	}{normalized, lanroute.Routes{Exit: lan.Exit}}) // another exit node with the same rule needs no new PAC
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(tuples)
	path := fmt.Sprintf("/proxy-%x.pac", digest)
	p.pacMu.Lock()
	defer p.pacMu.Unlock()
	if p.pacBodies == nil {
		p.pacBodies = make(map[string][]byte)
	}
	if p.pacPublished && p.pacExit == "" && lan.Exit != "" { // not at the start of this process
		p.pacSwitched = time.Now()
	}
	p.pacPublished = true
	p.pacRoutes, p.pacExit, p.pacExitNode, p.pacDirect = routes, lan.Exit, lan.ExitNode, lan.ExitDirect
	if _, exists := p.pacBodies[path]; !exists {
		p.pacBodies[path] = payload
	}
	installedPath := strings.TrimPrefix(installed, "http://"+p.ProxyAddress)
	for key := range p.pacBodies {
		if key != path && key != installedPath {
			delete(p.pacBodies, key)
		}
	}
	return "http://" + p.ProxyAddress + path, nil
}

// idle reports that the last published PAC sends nothing here: the system setting is not needed.
func (p *AccessProxy) idle() bool {
	p.pacMu.RLock()
	defer p.pacMu.RUnlock()
	return len(p.pacRoutes) == 0 && p.pacExit == ""
}

func writePAC(writer http.ResponseWriter, payload []byte) error {
	writer.Header().Set("Cache-Control", "no-store, max-age=0")
	writer.Header().Set("Content-Type", "application/x-ns-proxy-autoconfig")
	writer.Header().Set("X-Content-Type-Options", "nosniff")
	writer.WriteHeader(http.StatusOK)
	_, err := writer.Write(payload)
	return err
}
