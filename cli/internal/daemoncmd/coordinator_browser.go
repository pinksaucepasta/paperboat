package daemoncmd

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// prepareBrowserGatewayLocked binds the public wildcard address once. Every
// dial is bound to an exact route from the authenticated service snapshot.
func (c *Coordinator) prepareBrowserGatewayLocked(ctx context.Context, client guardedNameClient, routes map[string]splitdns.BrowserRoute, aliases map[string]string) (web guardedWebRoute, err error) {
	base := splitdns.BrowserGatewayHostname
	if old, ok := c.webRoutes[base]; ok {
		c.retryBrowserHTTPLocked(ctx, client, old.proxy)
		if maps.Equal(old.browserRoutes, routes) {
			// A per-port listener that could not start is tried again on every reconciliation, like a native port.
			c.addBrowserPortListeners(ctx, client, netip.MustParseAddr(splitdns.BrowserGatewayIP), routes, old.proxy, old.ports)
			return old, nil
		}
		return c.updateBrowserGatewayLocked(ctx, client, old, routes, aliases)
	}
	denied, err := browserGatewayRoutes(routes, aliases)
	if err != nil {
		return guardedWebRoute{}, err
	}
	ip := netip.MustParseAddr(splitdns.BrowserGatewayIP)
	httpListener, err := c.acquireBrowserHTTPLocked(ctx, client, ip)
	if err != nil {
		return guardedWebRoute{}, err
	}
	var httpsListener net.Listener
	defer func() {
		if err != nil {
			causes := []error{err}
			if httpListener != nil {
				causes = append(causes, lifecycleCleanup(httpListener.Close()))
			}
			if httpsListener != nil {
				causes = append(causes, lifecycleCleanup(httpsListener.Close()))
			}
			err = coordinatorFailure("local browser gateway could not initialize", causes...)
		}
	}()
	httpsListener, err = client.Acquire(ctx, base, ip, 443)
	if err != nil {
		err = coordinatorOperationFailure("browser_https_listener", err)
		return guardedWebRoute{}, err
	}
	if err := c.replaceAliases(ctx, client, aliases); err != nil {
		return guardedWebRoute{}, coordinatorOperationFailure("browser_aliases", err)
	}
	if err := c.issueBrowserRouteCertificates(client, routes, nil); err != nil {
		return guardedWebRoute{}, err
	}
	state := &browserGatewayState{}
	state.set(routes, denied)
	life := c.ctx // the handshake's certificate and trust steps also end when Stop cancels the coordinator
	proxy, err := splitdns.NewProxy(splitdns.ProxyConfig{ConsoleURL: c.cfg.ConsoleURL, Listing: c.pageListing, Offline: c.offlineName, BlockedPort: c.cfg.BlockedPort, DeniedHosts: denied, Domain: c.localDomain(), Domains: c.private.served, Routes: routes, IssueCertificate: func(certCtx context.Context, asked string) (tls.Certificate, error) {
		certCtx, cancel := context.WithCancel(certCtx)
		defer cancel()
		if life != nil {
			defer context.AfterFunc(life, cancel)()
		}
		hostname, _ := splitdns.RoutedName(asked, c.localDomain(), c.private.served()) // the certificate is for the asked name
		current, deniedNow := state.get()
		if deniedNow[hostname] {
			return tls.Certificate{}, errors.New("configured browser alias destination is unavailable")
		}
		if hostname == c.localDomain() { // the bare-domain page: no machine or port behind it
			return c.issueBrowserCertificate(certCtx, client, asked, "", 0)
		}
		route, ok := browserRouteForHostDomain(current, hostname, c.localDomain())
		if !ok && c.offlineName(hostname) != nil {
			return c.issueBrowserCertificate(certCtx, client, offlineCertificateName(asked, hostname, c.localDomain()), "", 0)
		}
		if !ok {
			return tls.Certificate{}, errors.New("unregistered browser certificate route")
		}
		return c.issueBrowserCertificate(certCtx, client, asked, route.MachineID, route.Port)
	}, RevocationList: func(crlCtx context.Context, _ string) ([]byte, []byte, error) {
		issuer, ok := client.(interface {
			Certificate(context.Context, string) (machineguard.CertificateBundle, error)
		})
		if !ok {
			return nil, nil, errors.New("local certificate status service is unavailable")
		}
		current, _ := state.get()
		names := slices.Collect(maps.Keys(current))
		if c.cfg.LAN != nil { // with no route at all an offline machine's certificate still needs its list
			offline, _ := c.cfg.LAN.OfflineNames()
			names = append(names, offline...)
		}
		for _, name := range names {
			if strings.HasPrefix(name, "*.") {
				continue
			}
			bundle, err := issuer.Certificate(crlCtx, name)
			if err != nil {
				return nil, nil, err
			}
			root, rest := pem.Decode(bundle.RootCAPEM)
			if root == nil || root.Type != "CERTIFICATE" || len(strings.TrimSpace(string(rest))) != 0 {
				return nil, nil, errors.New("invalid local certificate issuer")
			}
			return root.Bytes, bundle.RevocationListDER, nil
		}
		return nil, nil, errors.New("no active browser routes")
	}, AwaitRoute: func(ctx context.Context, hostname string) bool {
		return c.awaitBrowserRoute(ctx, state, hostname)
	}, DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
		route, ok := splitdns.MatchedRoute(ctx)
		if !ok {
			return nil, errors.New("browser service dial without a matched route")
		}
		_, rawPort, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		port, err := strconv.Atoi(rawPort)
		if err != nil {
			return nil, err
		}
		if route.ServiceID != "" {
			return c.cfg.DialService(ctx, route.ServiceID, uint16(port))
		}
		return c.cfg.DialMachine(ctx, route.MachineID, port)
	}})
	if err == nil {
		var plain net.Listener // nil while another program owns :80
		if httpListener != nil {
			plain = &limitedListener{Listener: httpListener, permits: c.connections, ctx: context.WithoutCancel(ctx)}
		}
		err = proxy.StartListeners(plain, &limitedListener{Listener: httpsListener, permits: c.connections, ctx: context.WithoutCancel(ctx)})
	}
	if err != nil {
		return guardedWebRoute{}, coordinatorOperationFailure("browser_proxy", err)
	}
	web = guardedWebRoute{proxy: proxy, base: base, browserRoutes: routes, state: state, ports: map[int]bool{}}
	c.addBrowserPortListeners(ctx, client, ip, routes, proxy, web.ports)
	c.webRoutes[base] = web
	return web, nil
}

// offlineName is splitdns.ProxyConfig.Offline.
func (c *Coordinator) offlineName(name string) *lanroute.Refusal {
	if c.cfg.LAN == nil {
		return nil
	}
	return c.cfg.LAN.Offline(name)
}

// offlineCertificateName is the name whose certificate covers asked, a name of an offline machine or a short one: the machine's
// own, and for a name under one of its devices (<app>.<device>.<machine>) any port of that device. local is asked under domain,
// the local access domain; only their endings differ.
func offlineCertificateName(asked, local, domain string) string {
	labels := strings.Split(strings.TrimSuffix(local, "."+domain), ".")
	if len(labels) > 2 {
		return "443" + strings.TrimPrefix(asked, labels[0])
	}
	return strings.TrimPrefix(asked, strings.Join(append(labels[:len(labels)-1:len(labels)-1], ""), "."))
}

// replaceAliases registers aliases. The names of offline machines only carry a notice, so when the guard refuses the set it is
// tried without them: they never cost a machine that is online its names.
func (c *Coordinator) replaceAliases(ctx context.Context, client guardedNameClient, aliases map[string]string) error {
	err := client.ReplaceAliases(ctx, aliases)
	if err == nil || len(c.offlineAliases) == 0 || ctx.Err() != nil {
		return err
	}
	routed := maps.Clone(aliases)
	maps.DeleteFunc(routed, func(name, _ string) bool { return c.offlineAliases[name] })
	if len(routed) == len(aliases) {
		return err
	}
	return client.ReplaceAliases(ctx, routed)
}

// offlineAliasesLocked registers the names of offline machines with the guard, which signs for registered names only, so the
// gateway can say over HTTPS that the machine is offline. Nothing is routed for them. It reports whether there are any.
func (c *Coordinator) offlineAliasesLocked(aliases *browserAliasSet) bool {
	c.offlineAliases = map[string]bool{}
	if c.cfg.LAN == nil {
		return false
	}
	add := func(name, target string) bool {
		if _, routed := aliases.names[name]; routed || !aliases.add(name, target) {
			return false
		}
		c.offlineAliases[name] = true
		return true
	}
	machines, short := c.cfg.LAN.OfflineNames()
	for _, name := range machines {
		machine := strings.TrimSuffix(name, "."+c.localDomain())
		if host, err := splitdns.BrowserHostname(machine, 443, c.localDomain()); err == nil && machine != "gateway" && add(host, splitdns.BrowserGatewayHostname) {
			add("*."+name, host)
		}
	}
	for _, name := range short {
		label, _, err := splitdns.ParseBrowserHostname(name, c.localDomain())
		if err == nil && label != "gateway" && c.machineAliases[label] == 0 {
			add(name, splitdns.BrowserGatewayHostname)
		}
	}
	return len(c.offlineAliases) > 0
}

// acquireBrowserHTTPLocked binds the gateway's :80. Another program there (HTTP.sys holds 0.0.0.0:80 on stock
// Windows) turns off only the http:// links: https:// URLs on :443 do not need it. It returns a nil listener then
// and sets browserHTTPBusy, so pb doctor names the owner and the reconcile retry binds :80 once it is free.
func (c *Coordinator) acquireBrowserHTTPLocked(ctx context.Context, client guardedNameClient, ip netip.Addr) (net.Listener, error) {
	listener, err := client.Acquire(ctx, splitdns.BrowserGatewayHostname, ip, 80)
	if errors.Is(err, machineguard.ErrPortInUse) || errors.Is(err, machineguard.ErrListenerRefused) {
		c.browserHTTPBusy, c.browserGatewayOwner = true, gatewayRefusedBy(err)
		return nil, nil
	}
	if err != nil {
		return nil, coordinatorOperationFailure("browser_http_listener", err)
	}
	return listener, nil
}

// retryBrowserHTTPLocked adds :80 to a running gateway that started without it. A failure leaves https:// serving.
func (c *Coordinator) retryBrowserHTTPLocked(ctx context.Context, client guardedNameClient, proxy *splitdns.Proxy) {
	if proxy.ServesHTTP() {
		return
	}
	listener, err := c.acquireBrowserHTTPLocked(ctx, client, netip.MustParseAddr(splitdns.BrowserGatewayIP))
	if err == nil && listener != nil {
		if err = proxy.AddHTTPListener(&limitedListener{Listener: listener, permits: c.connections, ctx: context.WithoutCancel(ctx)}); err != nil {
			err = errors.Join(err, lifecycleCleanup(listener.Close()))
		}
	}
	if err != nil {
		c.browserHTTPBusy = true
		diagnosticlog.TryWarn("browser gateway port 80 could not be served; https:// browser URLs keep working", "error", err)
	}
}

// updateBrowserGatewayLocked applies changed routes to the running gateway: certificates for new names
// first, then the routes, aliases and per-port listeners, without stopping the :80/:443 listeners. A
// rebuild left a just-started service unreachable (TLS internal error, connection refused) until the
// new gateway was up (private-https to a fresh port).
func (c *Coordinator) updateBrowserGatewayLocked(ctx context.Context, client guardedNameClient, old guardedWebRoute, routes map[string]splitdns.BrowserRoute, aliases map[string]string) (guardedWebRoute, error) {
	denied, err := browserGatewayRoutes(routes, aliases)
	if err != nil {
		return guardedWebRoute{}, err
	}
	if err := c.replaceAliases(ctx, client, aliases); err != nil {
		return guardedWebRoute{}, coordinatorOperationFailure("browser_aliases", err)
	}
	if err := c.issueBrowserRouteCertificates(client, routes, old.browserRoutes); err != nil {
		return guardedWebRoute{}, err
	}
	if err := old.proxy.SetRoutes(routes, denied); err != nil {
		return guardedWebRoute{}, coordinatorOperationFailure("browser_proxy", err)
	}
	old.state.set(routes, denied)
	wanted := browserListenerPorts(routes)
	for port := range old.ports {
		if !wanted[port] {
			_ = old.proxy.RemovePortListener(port)
			delete(old.ports, port)
		}
	}
	c.addBrowserPortListeners(ctx, client, netip.MustParseAddr(splitdns.BrowserGatewayIP), routes, old.proxy, old.ports)
	old.browserRoutes = routes
	c.webRoutes[old.base] = old
	return old, nil
}

// listedPages is one inventory's listed machines, with the selected workspace's services, and which of them each local name means.
type listedPages struct {
	byID  map[string]api.MachineServicesMachine
	owner map[string]string
}

// pageListing is splitdns.ProxyConfig.Listing over the last inventory.
func (c *Coordinator) pageListing(alias, machineID string) (api.MachineServicesMachine, bool) {
	listed := c.pages.Load()
	if listed == nil {
		return api.MachineServicesMachine{}, false
	}
	if machineID == "" {
		machineID = listed.owner[strings.ToLower(alias)]
	}
	listing, ok := listed.byID[machineID]
	return listing, ok
}

// browserGatewayRoutes validates routes and returns the denied alias hostnames.
func browserGatewayRoutes(routes map[string]splitdns.BrowserRoute, aliases map[string]string) (map[string]bool, error) {
	byAddress := make(map[string]string, len(routes))
	for _, route := range routes {
		if route.MachineID == "" {
			return nil, localAccessReason("a browser service has no authenticated machine identity")
		}
		address := net.JoinHostPort(route.Address.String(), strconv.Itoa(route.Port))
		if prior, exists := byAddress[address]; exists && prior != route.MachineID {
			return nil, localAccessReason("two machines claim one browser service address")
		}
		byAddress[address] = route.MachineID
	}
	denied := make(map[string]bool)
	for name, target := range aliases {
		if target == "" {
			denied[name] = true
		}
	}
	return denied, nil
}

// issueBrowserRouteCertificates issues the certificate of every routed name not in previous. The local certificate
// service knows a name only after its aliases are replaced, so this runs after ReplaceAliases.
func (c *Coordinator) issueBrowserRouteCertificates(client guardedNameClient, routes, previous map[string]splitdns.BrowserRoute) error {
	// One stage budget for every new route, so N routes never hold c.mu for N certificate and trust steps; the
	// routes it does not reach leave the browser step pending, and the reconcile retry finishes them.
	ctx, cancel := c.stageCtx(c.cfg.ReconcileTimeout)
	defer cancel()
	issued := map[string]bool{} // one certificate covers every name under a machine's wildcard
	for name, route := range routes {
		if err := ctx.Err(); err != nil {
			return coordinatorOperationFailure("browser_certificate", err)
		}
		if strings.HasPrefix(name, "*.") {
			continue
		}
		if known, ok := previous[name]; ok && known == route {
			continue
		}
		if _, under, found := strings.Cut(name, "."); found && under != c.localDomain() {
			if issued[under] {
				continue
			}
			issued[under] = true
		}
		if _, err := c.issueBrowserCertificate(ctx, client, name, route.MachineID, route.Port); err != nil {
			return err
		}
	}
	return nil
}

// browserCertificateFailure reports whether the browser gateway could not start only because a
// browser certificate or its trust could not be installed.
func browserCertificateFailure(err error) bool {
	var operation coordinatorOperationError
	return errors.As(err, &operation) && operation.operation == "browser_certificate"
}

// observeBrowserTrustFailure records the failure once until browser URLs work again.
func (c *Coordinator) observeBrowserTrustFailure(ctx context.Context, err error) {
	c.reportMu.Lock()
	reported := c.browserTrustReported
	c.browserTrustReported = true
	c.reportMu.Unlock()
	if !reported {
		c.observe(ctx, "browser_certificate", err)
	}
	diagnosticlog.TryWarn("browser URLs are unavailable: the local browser certificate could not be installed; machine access is unaffected", "error", err)
}

// browserListenerPorts are the machine ports that get a per-port listener: https://<machine>:<port>.
func browserListenerPorts(routes map[string]splitdns.BrowserRoute) map[int]bool {
	ports := make(map[int]bool)
	for name, route := range routes {
		if strings.HasPrefix(name, "*.") || route.Port == 80 || route.Port == 443 {
			continue
		}
		ports[route.Port] = true
	}
	return ports
}

// addBrowserPortListeners makes https://<machine>.<domain>:<port> work for every routed port not in served, by
// serving the gateway address on that port, and records it. A port that cannot be served never degrades the
// other browser URLs: it is logged with its cause. A bind the guard refuses for another reason makes pb doctor
// name the step (browser_port_listener) and the reconcile retry tries it again; a port another program or the
// OS owns (machineguard.ErrPortInUse) is only logged, tried again at the next reconcile.
func (c *Coordinator) addBrowserPortListeners(ctx context.Context, client guardedNameClient, ip netip.Addr, routes map[string]splitdns.BrowserRoute, proxy *splitdns.Proxy, served map[int]bool) {
	for _, port := range slices.Sorted(maps.Keys(browserListenerPorts(routes))) {
		if served[port] {
			continue
		}
		acquireCtx, cancel := c.stageCtx(guardCallBudget) // its own budget: browser trust may have run long before it
		listener, err := client.Acquire(acquireCtx, splitdns.BrowserGatewayHostname, ip, port)
		cancel()
		if errors.Is(err, machineguard.ErrPortInUse) {
			// Another program (sshd on 22) or a Windows excluded port range owns the port: permanent, like a native port conflict.
			// Retrying and a doctor warning cannot fix it.
			diagnosticlog.TryInfo("browser port URL unavailable: another program or the OS owns the port", "port", port)
			continue
		}
		if err != nil {
			c.browserPortsPending = true
			diagnosticlog.TryWarn("browser port URL unavailable: the machine guard could not bind the port", "port", port, "error", err)
			continue
		}
		limited := &limitedListener{Listener: listener, permits: c.connections, ctx: context.WithoutCancel(ctx)}
		if err := proxy.AddPortListener(port, limited); err != nil {
			_ = limited.Close()
			c.browserPortsPending = true
			diagnosticlog.TryWarn("browser port URL unavailable: its listener could not start", "port", port, "error", err)
			continue
		}
		served[port] = true
	}
}

// BrowserURLs reports only currently protected and published browser routes.
func (c *Coordinator) BrowserURLs() map[string]map[int32]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := make(map[string]map[int32]string)
	for _, web := range c.webRoutes {
		for host, route := range web.browserRoutes {
			_, label, err := splitdns.ParseBrowserHostname(host, c.localDomain())
			if err != nil || label != strconv.Itoa(route.Port) {
				continue
			}
			if result[route.MachineID] == nil {
				result[route.MachineID] = make(map[int32]string)
			}
			result[route.MachineID][int32(route.Port)] = "https://" + host
		}
	}
	return result
}

// browserRouteForHostDomain admits a base machine URL only while one exact port
// route for that machine is registered. The base page never selects a forwarding port.
func browserRouteForHostDomain(routes map[string]splitdns.BrowserRoute, host, domain string) (splitdns.BrowserRoute, bool) {
	if route, ok := splitdns.ResolveBrowserRoute(routes, host, domain); ok {
		return route, true
	}
	for name, route := range routes {
		if strings.HasPrefix(name, "*.") {
			continue
		}
		if _, base, found := strings.Cut(name, "."); found && base == host {
			return route, true
		}
	}
	return splitdns.BrowserRoute{}, false
}

// browserTrustBudget bounds the whole browser-trust step (every certutil write in the user's stores).
const browserTrustBudget = 20 * time.Second

func (c *Coordinator) issueBrowserCertificate(ctx context.Context, client guardedNameClient, hostname, machineID string, port int) (returned tls.Certificate, resultErr error) {
	defer func() {
		if resultErr != nil {
			errorreport.CaptureGateway(ctx, errorreport.GatewayCertificate, "", resultErr)
		}
		resultErr = coordinatorOperationFailure("browser_certificate", resultErr)
	}()
	if c.cfg.IssueCertificate != nil {
		return c.cfg.IssueCertificate(ctx, hostname, machineID, port)
	}
	issuer, ok := client.(interface {
		Certificate(context.Context, string) (machineguard.CertificateBundle, error)
	})
	if !ok {
		return tls.Certificate{}, errors.New("local browser certificate service is unavailable; reinstall Paperboat")
	}
	callCtx, cancelCall := context.WithTimeout(ctx, guardCallBudget) // its own budget: never a trust step's leftovers
	bundle, err := issuer.Certificate(callCtx, hostname)
	cancelCall()
	if err != nil {
		return tls.Certificate{}, err
	}
	rootBlock, rest := pem.Decode(bundle.RootCAPEM)
	if rootBlock == nil || rootBlock.Type != "CERTIFICATE" || len(strings.TrimSpace(string(rest))) != 0 {
		return tls.Certificate{}, errors.New("invalid local certificate issuer")
	}
	root, err := x509.ParseCertificate(rootBlock.Bytes)
	if err != nil || !root.IsCA {
		return tls.Certificate{}, errors.New("local certificate issuer is not a certificate authority")
	}
	cert, err := tls.X509KeyPair(bundle.CertificatePEM, bundle.PrivateKeyPEM)
	if err != nil {
		return tls.Certificate{}, err
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return tls.Certificate{}, err
	}
	roots := x509.NewCertPool()
	roots.AddCert(root)
	if _, err = leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: hostname}); err != nil {
		return tls.Certificate{}, err
	}
	// The trust step has its own budget, ended by Stop (ctx is the browser stage's budget on the reconcile path, the
	// handshake's otherwise). A certutil write starts only with a full write budget left (machineguard).
	trustCtx, cancel := context.WithTimeout(ctx, browserTrustBudget)
	defer cancel()
	if err = machineguard.InstallUserTrust(trustCtx, bundle.RootCAPEM); err != nil {
		if os.Geteuid() != 0 {
			return tls.Certificate{}, fmt.Errorf("install browser certificate trust: %w", err)
		}
		// root's programs trust the system's list; only a browser root starts itself misses it, and pb trust names why.
		diagnosticlog.TryWarn("root's browsers do not trust the local certificate", "error", err)
	}
	return cert, nil
}

// browserGatewayPortOwner names the program that owns a browser gateway port (:80 or :443) as "name, PID n" when
// the OS can tell, else "" (macOS cannot name it cheaply). Our own guard is skipped: it may hold :80 when :443 is
// the busy one. A var so tests can name one.
var browserGatewayPortOwner = func() string {
	self, _ := os.Executable()
	for _, port := range []uint16{80, 443} {
		name, pid, ok := machineservices.ListenerOwner(port)
		if !ok || (name != "" && name == filepath.Base(self)) {
			continue
		}
		if name == "" {
			name = "unknown program"
		}
		return fmt.Sprintf("%s, PID %d", name, pid)
	}
	return ""
}

// gatewayRefusedBy names what keeps a gateway port from Paperboat: the kernel's rule, or the program that owns it.
func gatewayRefusedBy(err error) string {
	if machineguard.IsLowPortsRefused(err) {
		return machineguard.LowPortsRefused
	}
	return browserGatewayPortOwner()
}
