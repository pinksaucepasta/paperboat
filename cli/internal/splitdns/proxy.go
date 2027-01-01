package splitdns

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// ProxyConfig configures explicit local browser service routes.
type ProxyConfig struct {
	Domain string
	// Domains are the domains served now. Each is one more ending of every name under Domain.
	Domains          func() []string
	HTTPListenAddr   string // e.g. "127.100.0.1:80" or ":80" or custom
	HTTPSListenAddr  string // e.g. "127.100.0.1:443" or ":443" or custom
	Routes           map[string]BrowserRoute
	DeniedHosts      map[string]bool
	DialContext      func(context.Context, string, string) (net.Conn, error)
	IssueCertificate func(context.Context, string) (tls.Certificate, error)
	RevocationList   func(context.Context, string) ([]byte, []byte, error)
	// AwaitRoute is asked when a TLS hello names <port>.<machine> of a known machine whose port has no
	// route yet (a service that just started): it may refresh the machine's services and returns once
	// a route can have arrived, within ctx. Nil fails such a hello at once.
	AwaitRoute func(ctx context.Context, hostname string) bool
	// BlockedPort asks the server whether an access rule closes a machine's port to this user; nil when none does. Nil
	// leaves such a port with the page of one that nothing is published on.
	BlockedPort func(ctx context.Context, machineID string, port int) *lanroute.Refusal
	// ConsoleURL returns the console address linked from the bare-domain page when no machine is known;
	// only https URLs are used. Nil leaves the page without a link.
	ConsoleURL func(context.Context) string
	// Offline says that name, which has no route, is one of a machine that is offline.
	Offline func(name string) *lanroute.Refusal
	// Listing is the server's listing of published services, as this viewer gets it, of the machine machineID or,
	// with machineID "", of the machine the name alias means. Nil leaves the pages with ports only.
	Listing func(alias, machineID string) (api.MachineServicesMachine, bool)
	// Phone is the app's gateway: every listed machine has a page, also with nothing routed; the pages offer no pb
	// command; and their links keep the scheme the page was opened with, as a phone without Paperboat's certificate
	// installed opens them over http.
	Phone bool
}

// awaitRouteTimeout bounds how long a TLS hello waits for a just-started service's route.
const awaitRouteTimeout = 6 * time.Second

// blockedPortTimeout bounds the question to the server why a port has no route.
const blockedPortTimeout = 2 * time.Second

// Proxy serves only explicitly registered browser hostnames.
type Proxy struct {
	domain           string
	domains          func() []string
	mu               sync.RWMutex
	routes           map[string]BrowserRoute
	deniedHosts      map[string]bool
	machines         map[string][]string
	revocationList   func(context.Context, string) ([]byte, []byte, error)
	httpAddr         string
	httpsAddr        string
	httpServer       *http.Server
	httpsServer      *http.Server
	certCacheMu      sync.RWMutex
	transport        *http.Transport // replaced, with httpsTransports, when an address changes machine (SetRoutes)
	dialContext      func(context.Context, string, string) (net.Conn, error)
	httpsTransports  map[string]*http.Transport // by SNI host, bounded by maxHTTPSTransports
	localHostMu      sync.Mutex
	localHost        map[string]time.Time // route name + service address -> until when it is sent localhost (hostallow.go)
	issueCertificate func(context.Context, string) (tls.Certificate, error)
	awaitRoute       func(context.Context, string) bool
	blockedPort      func(context.Context, string, int) *lanroute.Refusal
	consoleURL       func(context.Context) string
	listing          func(string, string) (api.MachineServicesMachine, bool)
	offline          func(string) *lanroute.Refusal
	phone            bool
	reach            reachCache
	httpListener     net.Listener
	httpsListener    net.Listener
	portServers      []*http.Server
	portListeners    []net.Listener
	portNumbers      []int // published machine port of each per-port server, same order as portServers
	started          bool
	stopErr          error
}

// NewProxy creates a router for registered browser services.
func NewProxy(cfg ProxyConfig) (*Proxy, error) {
	if cfg.DialContext == nil {
		return nil, errors.New("splitdns proxy: authorized DialContext is required")
	}
	httpAddr := cfg.HTTPListenAddr
	if httpAddr == "" {
		httpAddr = "127.100.0.1:80"
	}
	httpsAddr := cfg.HTTPSListenAddr
	if httpsAddr == "" {
		httpsAddr = "127.100.0.1:443"
	}

	domain, err := NormalizeBrowserDomain(cfg.Domain)
	if err != nil {
		return nil, err
	}
	routes, denied, machines, err := browserRouteTable(cfg.Routes, cfg.DeniedHosts, domain)
	if err != nil {
		return nil, err
	}
	if cfg.Domains == nil {
		cfg.Domains = func() []string { return nil }
	}
	p := &Proxy{
		domain:           domain,
		domains:          cfg.Domains,
		routes:           routes,
		deniedHosts:      denied,
		machines:         machines,
		revocationList:   cfg.RevocationList,
		httpAddr:         httpAddr,
		httpsAddr:        httpsAddr,
		transport:        newPlainTransport(cfg.DialContext),
		dialContext:      cfg.DialContext,
		httpsTransports:  make(map[string]*http.Transport),
		issueCertificate: cfg.IssueCertificate,
		awaitRoute:       cfg.AwaitRoute,
		blockedPort:      cfg.BlockedPort,
		consoleURL:       cfg.ConsoleURL,
		listing:          cfg.Listing,
		offline:          cfg.Offline,
		phone:            cfg.Phone,
	}
	return p, nil
}

// RoutedName is host as the routes know it, under domain. others are more endings of the same names; ending is the one of them
// host has. Such a domain itself is not Paperboat's: it can be a website.
func RoutedName(host, domain string, others []string) (name, ending string) {
	for _, other := range others {
		if rest, ok := strings.CutSuffix(host, "."+other); ok {
			return rest + "." + domain, other
		}
	}
	return host, ""
}

// withEnding is the reverse of RoutedName: a name of the routes under the ending the browser used.
func (p *Proxy) withEnding(name, ending string) string {
	if ending == "" {
		return name
	}
	return strings.TrimSuffix(name, p.domain) + ending
}

// browserRouteTable validates explicit routes and denied hostnames and indexes the routed names by
// machine. NewProxy and SetRoutes share it, so a running proxy accepts exactly what a new one would.
func browserRouteTable(explicit map[string]BrowserRoute, deniedHosts map[string]bool, domain string) (map[string]BrowserRoute, map[string]bool, map[string][]string, error) {
	routes := make(map[string]BrowserRoute, len(explicit))
	for host, route := range explicit {
		_, _, parseErr := ParseBrowserHostname(strings.TrimPrefix(host, "*."), domain)
		wildcard := strings.HasPrefix(host, "*.")
		if wildcard {
			_, parseErr = BrowserWildcardPattern(strings.TrimSuffix(strings.TrimPrefix(host, "*."), "."+domain), domain)
		}
		if parseErr != nil || !route.Address.IsValid() || route.Port < 1 || route.Port > 65535 {
			return nil, nil, nil, errors.New("invalid explicit browser route")
		}
		routes[host] = route
	}
	for host, route := range routes {
		if !strings.HasPrefix(host, "*.") {
			continue
		}
		machine, _, _ := ParseBrowserHostname(strings.TrimPrefix(host, "*."), domain)
		numeric, err := BrowserHostname(machine, route.Port, domain)
		numericRoute := routes[numeric]
		numericRoute.HTTPS = route.HTTPS // the front desk's scheme may differ from the port's own
		if err != nil || numericRoute != route {
			return nil, nil, nil, errors.New("browser proxy requires the same authorized numeric route")
		}
	}
	denied := make(map[string]bool, len(deniedHosts))
	for host := range deniedHosts {
		_, label, err := ParseBrowserHostname(host, domain)
		if err != nil || label == "" || NumericBrowserLabel(label) {
			return nil, nil, nil, errors.New("invalid denied browser hostname")
		}
		if _, ok := routes[host]; ok {
			return nil, nil, nil, errors.New("browser hostname both denied and routed")
		}
		denied[host] = true
	}
	machines := make(map[string][]string)
	for host, route := range routes {
		if _, label, _ := ParseBrowserHostname(host, domain); strings.HasPrefix(host, "*.") || label == "" {
			continue // a top-level name is no machine's service
		}
		_, base, _ := strings.Cut(host, ".")
		if route.ServiceID == "" {
			machines[base] = append(machines[base], host)
		} else if _, ok := machines[base]; !ok && !route.OnePort { // what an app is named under can be a device
			machines[base] = nil // a LAN service is no port of its machine, and still gives it a page
		}
	}
	for base := range machines {
		sort.Strings(machines[base])
	}
	return routes, denied, machines, nil
}

type matchedRouteKey struct{}

// MatchedRoute is the route a proxied request matched. DialContext dials its machine or service, never the one
// an address leads to at dial time: routes and the caller's own state change independently, and a dial that looked the
// address up again could carry a request to the machine the address leads to after the change.
func MatchedRoute(ctx context.Context) (BrowserRoute, bool) {
	route, ok := ctx.Value(matchedRouteKey{}).(BrowserRoute)
	return route, ok && route.MachineID != ""
}

func newPlainTransport(dial func(context.Context, string, string) (net.Conn, error)) *http.Transport {
	return &http.Transport{DialContext: dial, ForceAttemptHTTP2: false, MaxIdleConns: 64, MaxIdleConnsPerHost: 8, IdleConnTimeout: 30 * time.Second, ResponseHeaderTimeout: 15 * time.Second}
}

// addressesMoved reports whether a machine address of before now leads to another machine or to none. The pools are
// keyed by the service's address and port, so a kept connection would otherwise carry the next request for that
// address to the machine it led to before.
func addressesMoved(before, after map[string]BrowserRoute) bool {
	owner := make(map[netip.Addr]string, len(after))
	for _, route := range after {
		owner[route.Address] = route.MachineID
	}
	for _, route := range before {
		if machine, ok := owner[route.Address]; !ok || machine != route.MachineID {
			return true
		}
	}
	return false
}

// SetRoutes replaces the routes and denied hostnames of a running proxy without stopping its listeners, so a service
// that just started is reachable at once instead of after a gateway restart. Cached certificates are issued per
// request, so names no longer routed are refused at the next hello.
func (p *Proxy) SetRoutes(explicit map[string]BrowserRoute, deniedHosts map[string]bool) error {
	routes, denied, machines, err := browserRouteTable(explicit, deniedHosts, p.domain)
	if err != nil {
		return err
	}
	p.certCacheMu.Lock()
	var retired []*http.Transport
	if addressesMoved(p.routes, routes) {
		// New pools: no connection made toward the old machine, idle or still busy, is ever handed out again.
		retired = append(retired, p.transport)
		for _, t := range p.httpsTransports {
			retired = append(retired, t)
		}
		p.transport, p.httpsTransports = newPlainTransport(p.dialContext), make(map[string]*http.Transport)
		p.localHostMu.Lock()
		p.localHost = nil // a service learned at an address that now belongs to another machine
		p.localHostMu.Unlock()
	}
	p.routes, p.deniedHosts, p.machines = routes, denied, machines
	p.certCacheMu.Unlock()
	for _, t := range retired {
		t.CloseIdleConnections()
	}
	return nil
}

// RemovePortListener stops serving the per-port listener bound to port, if there is one.
func (p *Proxy) RemovePortListener(port int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	index := slices.Index(p.portNumbers, port)
	if index < 0 {
		return nil
	}
	err := p.portServers[index].Close()
	p.portServers = slices.Delete(p.portServers, index, index+1)
	p.portListeners = slices.Delete(p.portListeners, index, index+1)
	p.portNumbers = slices.Delete(p.portNumbers, index, index+1)
	return err
}

// pageHost is the name whose page the plain-HTTP address addr stands for: the gateway's own address (the
// HTTPListenAddr host; the phone passes 100.127.0.1) is the bare domain, a machine's route address is that
// machine unless it announces port 80 itself. "" for any other address.
func (p *Proxy) pageHost(addr netip.Addr) string {
	if gateway, err := netip.ParseAddrPort(p.httpAddr); err == nil && gateway.Addr() == addr {
		return p.domain
	}
	p.certCacheMu.RLock()
	defer p.certCacheMu.RUnlock()
	for host, route := range p.routes {
		if _, base, _ := strings.Cut(host, "."); route.Address == addr && !strings.HasPrefix(host, "*.") && p.machines[base] != nil {
			if _, announced := p.routes["80."+base]; announced {
				return "" // the machine's own site answers on port 80, as the phone's and the laptop's listeners decide
			}
			return base
		}
	}
	return ""
}

// ServeHTTP implements http.Handler to dynamically reverse-proxy to target port.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, CRLPathPrefix) {
		p.serveCRL(w, r)
		return
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}

	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if addr, err := netip.ParseAddr(host); err == nil && r.TLS == nil {
		if name := p.pageHost(addr); name != "" {
			host = name // http://<gateway or machine address>/ is that page, as by name
		}
	}
	asked := host // the browser's name, which the certificate, the service and the page's links keep
	host, ending := RoutedName(host, p.domain, p.domains())
	routeHost := host
	// https://<machine>.<domain>:<port> arrives on a listener bound to that port; the
	// listener's port selects the same numeric route as https://<port>.<machine>.<domain>.
	if port, ok := p.servedLocalPort(r); ok {
		numeric, err := BrowserHostname(strings.TrimSuffix(host, "."+p.domain), port, p.domain)
		if err != nil || !strings.HasSuffix(host, "."+p.domain) {
			WriteError(w, http.StatusMisdirectedRequest, "This address doesn't match", unknownHostMessage, false)
			return
		}
		routeHost = numeric
	}
	p.certCacheMu.RLock()
	route, found := ResolveBrowserRoute(p.routes, routeHost, p.domain)
	// The pools of the routes just read: a route change retires them together (SetRoutes).
	plain, secure := p.transport, p.httpsTransports
	if p.deniedHosts[routeHost] {
		found = false
	}
	services, machine := p.machines[host]
	machine = machine || p.listedPhoneMachine(host)
	if routeHost != host {
		machine = false
	}
	p.certCacheMu.RUnlock()
	nameMatches := r.TLS == nil || strings.EqualFold(strings.TrimSuffix(r.TLS.ServerName, "."), asked)
	if !found && !machine && nameMatches {
		if refusal := p.refusedOffline(routeHost); refusal != nil {
			WriteError(w, http.StatusServiceUnavailable, refusal.Title(), refusal.Message, true)
			return
		}
	}
	if !found && !machine && nameMatches {
		if refusal := p.portBlocked(r.Context(), routeHost); refusal != nil {
			WriteError(w, http.StatusForbidden, refusal.Title(), refusal.Message, false)
			return
		}
	}
	if routeHost != host && !found {
		fault := errorreport.CaptureGateway(r.Context(), errorreport.GatewayRoute, "not_found", nil)
		w.Header().Set(supportref.Header, fault.SupportReference)
		WriteError(w, http.StatusNotFound, "Nothing is published here", "No service is published on this port of the machine. Start the application on the machine, or open a port it publishes.", false)
		return
	}
	if host == p.domain && routeHost == host && (r.TLS == nil || strings.EqualFold(strings.TrimSuffix(r.TLS.ServerName, "."), asked)) {
		// The bare local access domain lists this account's machines the gateway already routes.
		if !localPageRequest(w, r) {
			return
		}
		consoleURL := ""
		p.certCacheMu.RLock()
		known := len(p.machines) > 0
		p.certCacheMu.RUnlock()
		if !known && p.consoleURL != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			consoleURL = p.consoleURL(ctx)
			cancel()
		}
		p.certCacheMu.RLock()
		data := rootPageData(p.domain, consoleURL, p.machines, p.routes, p.pageLink(r, ending))
		p.certCacheMu.RUnlock()
		writePage(w, r, data)
		return
	}
	if !found && !machine && nameMatches && p.unpublishedNameSibling(host) != "" {
		WriteError(w, http.StatusNotFound, "Nothing is published here", unpublishedNameMessage, false)
		return
	}
	if (!found && !machine) || !nameMatches {
		WriteError(w, http.StatusMisdirectedRequest, "This address doesn't match", unknownHostMessage, false)
		return
	}
	if machine {
		p.serveMachinePage(w, r, host, ending, services)
		return
	}
	if p.serveDevicePage(w, r, routeHost, ending, route) {
		return
	}
	targetIP, targetPort := route.Address, route.Port
	reference := supportref.New()
	r = r.WithContext(context.WithValue(supportref.WithContext(r.Context(), reference), matchedRouteKey{}, route))
	w.Header().Set(supportref.Header, reference)

	targetURL := &url.URL{Scheme: "http", Host: net.JoinHostPort(targetIP.String(), strconv.Itoa(targetPort))}

	proxy := &httputil.ReverseProxy{Transport: plain}
	if route.HTTPS {
		targetURL.Scheme = "https"
		proxy.Transport = p.httpsTransport(secure, asked)
	}
	proxy.Rewrite = func(request *httputil.ProxyRequest) {
		request.SetURL(targetURL)
		request.Out.Host = p.originHost(request.In, routeHost, targetURL.Host, targetPort)
		if request.Out.Host != request.In.Host {
			rewriteOrigin(request.Out.Header, request.In.Host, request.Out.Host, targetURL.Scheme)
		}
		// Rewrite strips caller-provided Forwarded/X-Forwarded-* metadata.
		// Recreate the chain from the actual local request and TLS state only.
		request.SetXForwarded()
		request.Out.Header.Set(supportref.Header, reference)
	}
	proxy.ModifyResponse = func(response *http.Response) error {
		response.Header.Set(supportref.Header, reference)
		sentLocalhost := response.Request.Host != r.Host
		if sentLocalhost { // the service was sent localhost: its redirects and cookies name the browser's host again
			connectorprotocol.RestorePublicHost(response.Header, response.Request.Host, r.Host)
		}
		if connectorprotocol.IsSelfRedirect(response.Request.Method, asked, response.Request.URL.RequestURI(), response) {
			return errOriginRedirectLoop
		}
		if !sentLocalhost && r.Context().Value(hostResentKey{}) == nil && refusesHost(response) && p.markLocalHost(r, routeHost, targetURL.Host) {
			return errHostRefused
		}
		return nil
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		if errors.Is(err, errHostRefused) {
			proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), hostResentKey{}, true))) // the service is now sent localhost; once
			return
		}
		if errors.Is(err, errOriginRedirectLoop) {
			w.Header().Set("X-Paperboat-Error", "origin_redirect_loop")
			WriteError(w, http.StatusBadGateway, "This app redirects in a loop", originRedirectLoopMessage, false)
			return
		}
		// The error's own stage (grant, peer connect, target connect) wins over the gateway one, for the message too.
		fault := errorreport.CaptureGateway(r.Context(), errorreport.GatewayUpstream, "", err)
		w.Header().Set(supportref.Header, fault.SupportReference)
		if refusal := (*lanroute.Refusal)(nil); errors.As(err, &refusal) { // a LAN service: which reason, and what to do
			WriteError(w, http.StatusBadGateway, refusal.Title(), refusal.Message, true)
			return
		}
		WriteError(w, http.StatusBadGateway, "This app isn't responding", gatewayFailureMessage(fault.Stage), true)
	}

	proxy.ErrorLog = log.New(gatewayServerLog{}, "", 0) // a response cut off after its headers
	proxy.ServeHTTP(w, r)
}

// errOriginRedirectLoop: the service sent the browser back to the URL it asked for (IsSelfRedirect), which the browser
// would follow forever.
var errOriginRedirectLoop = errors.New("service redirects to the URL it was asked for")

const unknownHostMessage = "This is not an address Paperboat serves on this computer. Open the machine from the Paperboat console or `pb`."

// One text for a name nobody published and one this person may not use: it does not tell which.
const unpublishedNameMessage = "No service with this name is published on the machine, or you can't use it. `pb service ls` lists the ones you can open."

const originRedirectLoopMessage = "This app redirects to HTTPS, but Paperboat already serves it over HTTPS, so the browser would loop forever. " +
	"Open it as 443.<machine> (or set the machine's front desk to https), or turn off the app's own HTTP-to-HTTPS redirect."

// maxHTTPSTransports bounds the pooled HTTPS transports: a wildcard route takes any single label as its SNI.
const maxHTTPSTransports = 256

// httpsTransport returns the pooled transport that dials the service over TLS with serverName as SNI and no certificate
// verification: the hop is inside Paperboat's encrypted connection. pool is the map read with the request's route; once
// retired, a transport added to it is never handed out again.
func (p *Proxy) httpsTransport(pool map[string]*http.Transport, serverName string) *http.Transport {
	p.certCacheMu.Lock()
	defer p.certCacheMu.Unlock()
	if t := pool[serverName]; t != nil {
		return t
	}
	if len(pool) >= maxHTTPSTransports {
		for name, old := range pool {
			old.CloseIdleConnections()
			delete(pool, name)
			break
		}
	}
	t := &http.Transport{DialContext: p.dialContext, MaxIdleConns: 64, MaxIdleConnsPerHost: 8, IdleConnTimeout: 30 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 15 * time.Second,
		TLSClientConfig: &tls.Config{ServerName: serverName, InsecureSkipVerify: true}} //nolint:gosec // see above
	pool[serverName] = t
	return t
}

func gatewayFailureMessage(stage string) string {
	switch stage {
	case "grant_issue":
		return "Paperboat could not authorize this service. Check that the machine and port are still available to your account, then retry."
	case "peer_authority", "peer_connect":
		return "Paperboat could not connect to the machine. Check that it is online, then retry."
	case "stream_open":
		return "Paperboat could not open the service connection. Retry; if this continues, run `pb doctor`."
	case "target_connect":
		return "Paperboat could not reach the service on the machine. Check that the application is listening on this port, then retry."
	default:
		return "Paperboat could not complete the service request. Retry; if this continues, run `pb doctor`."
	}
}

// GetCertificate serves a locally trusted certificate only for an active route. For a name nobody published on a routed
// machine it serves that machine's own, which covers it, so the browser shows that nothing is published there instead of a
// TLS error; none is issued for the name.
func (p *Proxy) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	asked := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(hello.ServerName)), ".")
	serverName, ending := RoutedName(asked, p.domain, p.domains())
	permitted, machine := p.routedName(serverName)
	blocked := !permitted && !machine && p.portBlocked(hello.Context(), serverName) != nil
	if !permitted && !machine && !blocked && p.awaitRoute != nil && p.knownMachinePort(serverName) {
		// A service that just started is announced before its route reaches this gateway: wait for it
		// rather than failing the handshake (TLS internal error on a fresh port).
		ctx, cancel := context.WithTimeout(hello.Context(), awaitRouteTimeout)
		if p.awaitRoute(ctx, serverName) {
			permitted, machine = p.routedName(serverName)
		}
		cancel()
	}
	issueFor := serverName
	if !permitted && !machine && p.refusedOffline(serverName) == nil {
		issueFor = p.unpublishedNameSibling(serverName)
		if _, base, _ := strings.Cut(serverName, "."); blocked {
			issueFor = p.routedSibling(base)
		}
	}
	if issueFor == "" {
		errorreport.CaptureGateway(hello.Context(), errorreport.GatewayHandshake, "not_found", nil)
		return nil, errors.New("TLS name has no active browser route")
	}
	if p.issueCertificate == nil {
		errorreport.CaptureGateway(hello.Context(), errorreport.GatewayCertificate, "service_unavailable", nil)
		return nil, errors.New("trusted browser certificate provider is unavailable")
	}
	cert, err := p.issueCertificate(hello.Context(), p.withEnding(issueFor, ending))
	if err != nil {
		errorreport.CaptureGateway(hello.Context(), errorreport.GatewayCertificate, "", err)
		return nil, err
	}
	if !certificateUsable(&cert, asked, time.Now()) {
		errorreport.CaptureGateway(hello.Context(), errorreport.GatewayCertificate, "invalid_argument", nil)
		return nil, errors.New("browser certificate is expired or does not cover this route")
	}
	return &cert, nil
}

// refusedOffline is Offline's answer for name, nil without it.
func (p *Proxy) refusedOffline(name string) *lanroute.Refusal {
	if p.offline == nil {
		return nil
	}
	return p.offline(name)
}

// routedName reports whether name has an active route, or names a machine.
func (p *Proxy) routedName(name string) (permitted, machine bool) {
	p.certCacheMu.RLock()
	defer p.certCacheMu.RUnlock()
	_, permitted = ResolveBrowserRoute(p.routes, name, p.domain)
	if p.deniedHosts[name] {
		permitted = false
	}
	_, machine = p.machines[name]
	return permitted, machine || p.listedPhoneMachine(name) || name == p.domain // the bare domain serves the local access page
}

// knownMachinePort reports whether name is <port>.<machine> for a machine this gateway routes.
func (p *Proxy) knownMachinePort(name string) bool {
	label, base, ok := strings.Cut(name, ".")
	if !ok || !NumericBrowserLabel(label) {
		return false
	}
	p.certCacheMu.RLock()
	defer p.certCacheMu.RUnlock()
	_, known := p.machines[base]
	return known
}

// portBlocked is why name, <port>.<machine> of a machine this gateway routes, has no route when an access rule closes the port.
func (p *Proxy) portBlocked(ctx context.Context, name string) *lanroute.Refusal {
	if p.blockedPort == nil || p.listing == nil || !p.knownMachinePort(name) {
		return nil
	}
	label, base, _ := strings.Cut(name, ".")
	listed, ok := p.listing(strings.TrimSuffix(base, "."+p.domain), "")
	port, err := strconv.Atoi(label)
	if !ok || err != nil || port < 1 || port > 65535 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, blockedPortTimeout)
	defer cancel()
	return p.blockedPort(ctx, listed.MachineID, port)
}

// unpublishedNameSibling is a routed name of the same machine when name is <service>.<machine> of a machine this gateway
// routes and one a service can have (so not a port number), else "".
func (p *Proxy) unpublishedNameSibling(name string) string {
	label, base, _ := strings.Cut(name, ".")
	if !wire.ValidPortName(label) {
		return ""
	}
	return p.routedSibling(base)
}

// routedSibling is a routed name of the machine base, whose certificate covers every name of it, else "".
func (p *Proxy) routedSibling(base string) string {
	p.certCacheMu.RLock()
	defer p.certCacheMu.RUnlock()
	for _, sibling := range p.machines[base] {
		if _, routed := p.routes[sibling]; routed && !p.deniedHosts[sibling] {
			return sibling
		}
	}
	return ""
}

// servedPortKey carries a per-port server's published machine port in its request contexts.
type servedPortKey struct{}

// servedLocalPort reports the published port of a request that arrived on one of the per-port TLS listeners.
func (p *Proxy) servedLocalPort(r *http.Request) (int, bool) {
	port, served := r.Context().Value(servedPortKey{}).(int)
	return port, served
}

// AddPortListener serves TLS for https://<machine>.<domain>:<port> on a protected listener bound
// to that port. The listener must be added after the proxy has started; Stop closes it.
func (p *Proxy) AddPortListener(port int, listener net.Listener) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.started || p.httpsServer == nil {
		return errors.New("splitdns proxy: port listeners need a started HTTPS proxy")
	}
	// 80 and 443 are the proxy's own listeners; every other port, below 1024 included, may be served.
	if port < 1 || port > 65535 || port == 80 || port == 443 {
		return errors.New("splitdns proxy: invalid port listener")
	}
	if slices.Contains(p.portNumbers, port) {
		return errors.New("splitdns proxy: duplicate port listener")
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: p.GetCertificate}
	bound := tls.NewListener(listener, tlsConfig)
	// The port comes from the server the request arrived on, never from the request or from the listener's
	// address: on Windows the machine guard hands over a named pipe, whose address has no port (that refused
	// every per-port listener there), and a request can never select a port other than its listener's.
	served := context.WithValue(context.Background(), servedPortKey{}, port)
	server := &http.Server{Handler: p.served(), TLSConfig: tlsConfig, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10, ErrorLog: log.New(gatewayServerLog{}, "", 0),
		BaseContext: func(net.Listener) context.Context { return served }}
	p.portServers = append(p.portServers, server)
	p.portListeners = append(p.portListeners, bound)
	p.portNumbers = append(p.portNumbers, port)
	go serveGateway(server, bound)
	return nil
}

// served is the proxy as its servers run it.
func (p *Proxy) served() http.Handler {
	return httpaccess.Wrap(httpaccess.Options{Server: "split_dns", FailuresOnly: true}, p)
}

// Start starts the HTTP and HTTPS reverse-proxy servers.
func (p *Proxy) Start() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started {
		return nil
	}

	httpListener, err := net.Listen("tcp", p.httpAddr)
	if err != nil {
		return fmt.Errorf("listen HTTP proxy: %w", err)
	}
	var httpsListener net.Listener
	if p.issueCertificate != nil {
		httpsListener, err = net.Listen("tcp", p.httpsAddr)
		if err != nil {
			_ = httpListener.Close()
			p.httpListener = nil
			return fmt.Errorf("listen HTTPS proxy: %w", err)
		}
	}
	return p.startListenersLocked(httpListener, httpsListener)
}

// StartListeners serves on already-protected listeners supplied by the
// privileged machine guard. Listener ownership remains with Proxy until Stop.
func (p *Proxy) StartListeners(httpListener, httpsListener net.Listener) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started {
		return nil
	}
	// httpListener may be nil: another program on :80 (HTTP.sys on stock Windows) leaves only the http:// redirect off.
	if httpsListener == nil || p.issueCertificate == nil {
		return errors.New("splitdns proxy: a protected HTTPS listener and trusted certificates are required")
	}
	return p.startListenersLocked(httpListener, httpsListener)
}

// ServesHTTP reports whether the started proxy serves plain HTTP (:80).
func (p *Proxy) ServesHTTP() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.httpServer != nil
}

// AddHTTPListener serves plain HTTP on listener for a proxy started without one (its :80 was busy then).
func (p *Proxy) AddHTTPListener(listener net.Listener) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.started || p.httpServer != nil || listener == nil {
		return errors.New("splitdns proxy: no HTTP listener can be added")
	}
	p.httpListener = listener
	p.httpServer = &http.Server{Handler: p.served(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10, ErrorLog: log.New(gatewayServerLog{}, "", 0)}
	server := p.httpServer
	go serveGateway(server, listener)
	return nil
}

func (p *Proxy) startListenersLocked(httpListener, httpsListener net.Listener) error {
	p.stopErr = nil
	p.httpListener = httpListener
	if httpListener != nil {
		p.httpServer = &http.Server{Handler: p.served(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10, ErrorLog: log.New(gatewayServerLog{}, "", 0)}
	}
	if httpsListener != nil {
		tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: p.GetCertificate}
		p.httpsListener = tls.NewListener(httpsListener, tlsConfig)
		p.httpsServer = &http.Server{Handler: p.served(), TLSConfig: tlsConfig, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10, ErrorLog: log.New(gatewayServerLog{}, "", 0)}
	}
	p.started = true
	if p.httpServer != nil {
		httpServer, httpBoundListener := p.httpServer, p.httpListener
		go serveGateway(httpServer, httpBoundListener)
	}
	if p.httpsServer != nil {
		httpsServer, httpsBoundListener := p.httpsServer, p.httpsListener
		go serveGateway(httpsServer, httpsBoundListener)
	}
	return nil
}

func certificateUsable(cert *tls.Certificate, name string, now time.Time) bool {
	if cert == nil || len(cert.Certificate) == 0 {
		return false
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	return err == nil && !now.Before(leaf.NotBefore) && now.Before(leaf.NotAfter) && leaf.VerifyHostname(name) == nil
}

// Stop stops the proxy servers.
type proxyShutdownFailure struct{ cause error }

func (proxyShutdownFailure) Error() string   { return "local browser proxy shutdown failed" }
func (e proxyShutdownFailure) Unwrap() error { return e.cause }

// Only normal teardown may be suppressed: a listener already closed, or the machine guard that holds it closing the
// connection while we release (io.EOF). Independent release faults still belong to the shutdown owner, even when
// joined with those.
func proxyClosedOnly(err error) (pure bool) {
	defer func() {
		if recover() != nil {
			pure = false
		}
	}()
	pending := []error{err}
	leaves := 0
	for count := 0; len(pending) > 0; count++ {
		if count >= 16 {
			return false
		}
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if current == nil {
			return false
		}
		if current == net.ErrClosed || current == io.EOF {
			leaves++
			continue
		}
		if joined, ok := current.(interface{ Unwrap() []error }); ok {
			children := joined.Unwrap()
			if len(children) == 0 || len(children) > 16-len(pending) {
				return false
			}
			pending = append(pending, children...)
			continue
		}
		if wrapped, ok := current.(interface{ Unwrap() error }); ok {
			pending = append(pending, wrapped.Unwrap())
			continue
		}
		return false
	}
	return leaves > 0
}

func (p *Proxy) Stop(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	defer func() { // after the servers: requests they finished return their connections first
		p.certCacheMu.Lock()
		p.transport.CloseIdleConnections()
		for name, t := range p.httpsTransports {
			t.CloseIdleConnections()
			delete(p.httpsTransports, name)
		}
		p.certCacheMu.Unlock()
	}()
	if !p.started {
		return p.stopErr
	}
	var errs []error
	record := func(err error) {
		if err != nil && !proxyClosedOnly(err) {
			errs = append(errs, err)
		}
	}
	for _, server := range append([]*http.Server{p.httpServer, p.httpsServer}, p.portServers...) {
		if server != nil {
			if err := server.Shutdown(ctx); err != nil {
				// A canceled ctx is a requested stop (the daemon stopping for an update): closing the server
				// at once is the expected way out, not a cleanup fault. A deadline still is one.
				if !errors.Is(err, context.Canceled) {
					record(err)
				}
				record(server.Close())
			}
		}
	}
	if p.httpListener != nil {
		record(p.httpListener.Close())
		p.httpListener = nil
	}
	if p.httpsListener != nil {
		record(p.httpsListener.Close())
		p.httpsListener = nil
	}
	for _, listener := range p.portListeners {
		record(listener.Close())
	}
	p.portServers, p.portListeners, p.portNumbers = nil, nil, nil
	p.started = false
	if err := errors.Join(errs...); err != nil {
		p.stopErr = proxyShutdownFailure{cause: err}
	}
	return p.stopErr
}

// The numeric HTTP distribution point serves only validated public revocation
// metadata. It never resolves a route or opens an origin connection.
func (p *Proxy) serveCRL(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	host := r.Host // Windows' revocation fetch may send Host with the default port, as ServeHTTP's routes accept
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if r.TLS != nil || r.URL.RawQuery != "" || host != BrowserGatewayIP || len(r.URL.Path) != len(CRLPathPrefix)+64+4 || p.revocationList == nil {
		http.NotFound(w, r)
		return
	}
	rootDER, der, err := p.revocationList(r.Context(), r.URL.Path)
	if err != nil || CRLPath(rootDER) != r.URL.Path {
		http.NotFound(w, r)
		return
	}
	list, err := ValidateCRL(rootDER, der, time.Now())
	if err != nil {
		http.Error(w, "Local certificate status unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/pkix-crl")
	w.Header().Set("Content-Length", strconv.Itoa(len(der)))
	w.Header().Set("Cache-Control", "max-age="+strconv.FormatInt(int64(time.Until(list.NextUpdate).Seconds()), 10))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method == http.MethodGet {
		_, _ = w.Write(der)
	}
}

// serveGateway serves listener until Stop or RemovePortListener closes server. A listener that ends any other way
// leaves this machine's local and browser URLs failing until the gateway restarts, so it is captured.
func serveGateway(server *http.Server, listener net.Listener) {
	defer safego.Report()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		errorreport.CaptureGateway(context.Background(), errorreport.GatewayAccept, "", err)
	}
}

// gatewayServerLog takes a gateway server's error lines. Only their kind is reported, never their text (addresses).
// A refusal this gateway made itself is already reported where it was made.
type gatewayServerLog struct{}

func (gatewayServerLog) Write(line []byte) (int, error) {
	text := string(line)
	switch {
	// A handler panic and a failed accept come first: their lines can also name a reset.
	case strings.Contains(text, "http: panic serving"):
		errorreport.CaptureGateway(context.Background(), errorreport.GatewayPanic, "internal", nil)
	case strings.Contains(text, "http: Accept error"):
		errorreport.CaptureGateway(context.Background(), errorreport.GatewayAccept, "system_error", nil)
	case strings.Contains(text, "connection reset"), strings.Contains(text, "forcibly closed"), strings.Contains(text, "broken pipe"):
		errorreport.CaptureGateway(context.Background(), errorreport.GatewayReset, "connection_reset", nil)
	case strings.Contains(text, "TLS handshake error") && !strings.Contains(text, "no active browser route") && !strings.HasSuffix(strings.TrimSpace(text), "EOF"):
		errorreport.CaptureGateway(context.Background(), errorreport.GatewayHandshake, "invalid_request", nil)
	}
	return len(line), nil
}

// retryQuery is the machine page's Retry link: it checks the machine again instead of reusing the last result.
const retryQuery = "retry=1"

// pageQuery reads a local page's query: the asked tab ("" is the page's own choice) and Retry.
func pageQuery(raw string) (tab string, retry, ok bool) {
	rest, found := strings.CutPrefix(raw, "tab=")
	if !found {
		return "", raw == retryQuery, raw == "" || raw == retryQuery
	}
	tab, rest, _ = strings.Cut(rest, "&")
	return tab, rest == retryQuery, (tab == "services" || tab == "ports") && (rest == "" || rest == retryQuery)
}

// localPageRequest admits GET or HEAD of / only for the local access pages.

func localPageRequest(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return false
	}
	if _, _, ok := pageQuery(r.URL.RawQuery); !ok || r.URL.Path != "/" {
		http.NotFound(w, r)
		return false
	}
	return true
}
