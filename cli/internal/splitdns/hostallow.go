package splitdns

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// A dev server (Vite server.allowedHosts, webpack-dev-server allowedHosts, Rails config.hosts, Django
// ALLOWED_HOSTS) refuses the Host it does not know: the browser's <port>.<machine>.<domain>. It accepts an IP and
// localhost, so the service opens by its address and not by its name. The gateway sends such a service
// localhost:<port> instead of the name, as a developer opening it on the machine would. Only a service that
// refused the name is treated so (an app that checks Origin against Host keeps getting the name), and only the
// route's own service is addressed: the TCP target is fixed by the route, the Host only picks a virtual host there.
// Reference products keep the Host (tailscale serve, cloudflared) or rewrite it only on request (ngrok
// --host-header), leaving the user to edit the dev server's config; here no config is edited.

// hostRefusals are the bodies dev servers answer a refused Host with.
var hostRefusals = []string{
	"Blocked request. This host", // Vite
	"Invalid Host header",        // webpack-dev-server
	"Blocked host",               // Rails: "Blocked hosts: ..."
	"Invalid HTTP_HOST header",   // Django DisallowedHost
}

const (
	hostRefusalPeek = 4096
	// localHostTTL bounds how long a service keeps the localhost Host after it refused the name: a different app
	// on the same port later is sent the name again.
	localHostTTL = 10 * time.Minute
)

// hostResentKey marks a request already sent a second time for its Host.
type hostResentKey struct{}

// errHostRefused ends the first attempt of a request the service refused for its Host; it is sent again.
var errHostRefused = errors.New("service refused the browser's host name")

// refusesHost reports whether response is a dev server's Host refusal. It reads at most hostRefusalPeek bytes of
// a 400 or 403 body and puts them back, so a refusal that is passed on stays whole.
func refusesHost(response *http.Response) bool {
	if response.StatusCode != http.StatusForbidden && response.StatusCode != http.StatusBadRequest {
		return false
	}
	peek, _ := io.ReadAll(io.LimitReader(response.Body, hostRefusalPeek))
	response.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(peek), response.Body), response.Body}
	if response.Header.Get("Content-Encoding") == "gzip" { // a refusal behind compression middleware (Django GZipMiddleware, Rack::Deflater)
		if reader, err := gzip.NewReader(bytes.NewReader(peek)); err == nil {
			peek, _ = io.ReadAll(io.LimitReader(reader, hostRefusalPeek)) // the cut-off tail of the stream is no error here
		}
	}
	for _, marker := range hostRefusals {
		if bytes.Contains(peek, []byte(marker)) {
			return true
		}
	}
	return false
}

// maxLocalHosts bounds the learned services: a wildcard route takes any single label as its name.
const maxLocalHosts = 256

// originHost is the Host the service is sent for the browser's request to the route name (target is its ip:port):
// the name, or localhost:<port> while the service is marked as having refused the name. Each use renews the mark.
func (p *Proxy) originHost(request *http.Request, name, target string, port int) string {
	key := name + " " + target
	p.localHostMu.Lock()
	defer p.localHostMu.Unlock()
	if until, ok := p.localHost[key]; ok && time.Now().Before(until) {
		p.localHost[key] = time.Now().Add(localHostTTL)
		return net.JoinHostPort("localhost", strconv.Itoa(port))
	}
	return request.Host
}

// markLocalHost records that the service at target refused the route name; it reports whether request can be sent
// again (a GET or HEAD without a body, whose first attempt had no effect). The mark is per name, so a front desk
// that serves the other names of a wildcard route by their Host keeps getting them.
func (p *Proxy) markLocalHost(request *http.Request, name, target string) bool {
	p.localHostMu.Lock()
	if p.localHost == nil || len(p.localHost) >= maxLocalHosts {
		p.localHost = make(map[string]time.Time)
	}
	p.localHost[name+" "+target] = time.Now().Add(localHostTTL)
	p.localHostMu.Unlock()
	return (request.Method == http.MethodGet || request.Method == http.MethodHead) &&
		(request.Body == nil || request.Body == http.NoBody)
}

// rewriteOrigin gives a request sent localhost the Origin of that host when the browser sent its own (same-origin)
// name: webpack-dev-server checks Origin against its allow-list on the hot-reload websocket as it checks Host. An
// Origin of any other site stays as sent, so cross-site checks of the app keep working.
func rewriteOrigin(header http.Header, publicHost, originHost, scheme string) {
	origin, err := url.Parse(header.Get("Origin"))
	if err != nil || !strings.EqualFold(origin.Host, publicHost) {
		return
	}
	origin.Scheme, origin.Host = scheme, originHost
	header.Set("Origin", origin.String())
}
