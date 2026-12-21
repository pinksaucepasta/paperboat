package splitdns

import (
	"compress/gzip"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

const viteRefusal = "Blocked request. This host (\"3000.studio." + testBrowserDomain + "\") is not allowed.\nTo allow this host, add it to `server.allowedHosts` in vite.config.js."

// allowListOrigin answers like a dev server with a Host allow-list: localhost and IP hosts pass, any other is
// refused with refusal. It records the Hosts it saw.
type allowListOrigin struct {
	*httptest.Server
	mu    sync.Mutex
	hosts []string
}

func newAllowListOrigin(t *testing.T, status int, refusal string) *allowListOrigin {
	t.Helper()
	origin := &allowListOrigin{}
	origin.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin.mu.Lock()
		origin.hosts = append(origin.hosts, r.Host)
		origin.mu.Unlock()
		name, _, _ := net.SplitHostPort(r.Host)
		if name != "localhost" && net.ParseIP(name) == nil {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, refusal)
			return
		}
		if r.URL.Path == "/redirect" {
			w.Header().Set("Location", "http://"+r.Host+"/next")
			w.Header().Add("Set-Cookie", "sid=1; Domain=localhost; Path=/")
			w.WriteHeader(http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "ok "+r.Method+" "+r.Header.Get("X-Forwarded-Host"))
	}))
	t.Cleanup(origin.Close)
	return origin
}

func (o *allowListOrigin) seen() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.hosts...)
}

func newHostProxy(t *testing.T, origin *allowListOrigin) (*Proxy, string, string) {
	t.Helper()
	_, portText, _ := net.SplitHostPort(origin.Listener.Addr().String())
	port, _ := net.LookupPort("tcp", portText)
	name := "3000.studio." + testBrowserDomain
	proxy, err := NewProxy(ProxyConfig{Domain: testBrowserDomain, DialContext: (&net.Dialer{}).DialContext,
		Routes: map[string]BrowserRoute{name: {Address: netip.MustParseAddr("127.0.0.1"), Port: port}}})
	if err != nil {
		t.Fatal(err)
	}
	return proxy, name, portText
}

func serve(proxy *Proxy, method, host, path string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "http://"+host+path, nil)
	recorder := httptest.NewRecorder()
	proxy.ServeHTTP(recorder, request)
	return recorder
}

// A dev server with a Host allow-list refuses the browser's private-name host (*.<browser domain>); the gateway must reach it
// without the user editing its config: the first GET is sent again with localhost, and the service keeps being sent it.
func TestGatewayReachesDevServerThatRefusesTheBrowserHostName(t *testing.T) {
	for name, refusal := range map[string]struct {
		status int
		body   string
	}{
		"vite":    {http.StatusForbidden, viteRefusal},
		"webpack": {http.StatusForbidden, "Invalid Host header"},
		"rails":   {http.StatusForbidden, "<html>Blocked hosts: x</html>"},
		"django":  {http.StatusBadRequest, "Invalid HTTP_HOST header: 'x'. You may need to add 'x' to ALLOWED_HOSTS."},
	} {
		t.Run(name, func(t *testing.T) {
			origin := newAllowListOrigin(t, refusal.status, refusal.body)
			proxy, host, port := newHostProxy(t, origin)

			first := serve(proxy, http.MethodGet, host, "/")
			if first.Code != http.StatusOK || first.Body.String() != "ok GET "+host {
				t.Fatalf("first GET = %d %q, want 200 with the browser's name as X-Forwarded-Host", first.Code, first.Body.String())
			}
			if got := origin.seen(); len(got) != 2 || got[0] != host || got[1] != "localhost:"+port {
				t.Fatalf("hosts the service saw = %v, want the name once, then localhost:%s", got, port)
			}

			// Learned: no second refused attempt, and a request with a body works at once.
			post := serve(proxy, http.MethodPost, host, "/")
			if post.Code != http.StatusOK {
				t.Fatalf("POST after learning = %d %q", post.Code, post.Body.String())
			}
			if got := origin.seen(); len(got) != 3 || got[2] != "localhost:"+port {
				t.Fatalf("hosts after POST = %v", got)
			}

			// The app named itself localhost in a redirect and a cookie: the browser gets its own host back.
			redirect := serve(proxy, http.MethodGet, host, "/redirect")
			if location := redirect.Header().Get("Location"); location != "https://"+host+"/next" {
				t.Fatalf("Location = %q, want https://%s/next", location, host)
			}
			if cookie := redirect.Header().Get("Set-Cookie"); strings.Contains(strings.ToLower(cookie), "domain") {
				t.Fatalf("Set-Cookie = %q keeps Domain=localhost", cookie)
			}
		})
	}
}

// A request with a body is not sent twice: the refusal reaches the caller whole, and the next GET succeeds.
func TestGatewayDoesNotResendABodyRequestRefusedForItsHost(t *testing.T) {
	origin := newAllowListOrigin(t, http.StatusForbidden, viteRefusal)
	proxy, host, _ := newHostProxy(t, origin)

	send := func() *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		proxy.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "http://"+host+"/", strings.NewReader("data")))
		return recorder
	}
	if first := send(); first.Code != http.StatusForbidden || first.Body.String() != viteRefusal {
		t.Fatalf("first POST = %d %q, want the service's refusal untouched", first.Code, first.Body.String())
	}
	if second := send(); second.Code != http.StatusOK { // the refusal taught the gateway
		t.Fatalf("second POST = %d %q", second.Code, second.Body.String())
	}
	if n := len(origin.seen()); n != 2 {
		t.Fatalf("service saw %d requests, want 2 (refused POST, then POST)", n)
	}
}

// A service that accepts the name is sent the name; a plain 403 is passed on once, never retried.
func TestGatewayKeepsTheBrowserHostNameForServicesThatAcceptIt(t *testing.T) {
	var mu sync.Mutex
	var hosts []string
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hosts = append(hosts, r.Host)
		mu.Unlock()
		if r.URL.Path == "/admin" {
			http.Error(w, "forbidden: sign in first", http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer origin.Close()
	_, portText, _ := net.SplitHostPort(origin.Listener.Addr().String())
	port, _ := net.LookupPort("tcp", portText)
	host := "3000.studio." + testBrowserDomain
	proxy, err := NewProxy(ProxyConfig{Domain: testBrowserDomain, DialContext: (&net.Dialer{}).DialContext,
		Routes: map[string]BrowserRoute{host: {Address: netip.MustParseAddr("127.0.0.1"), Port: port}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := serve(proxy, http.MethodGet, host, "/"); got.Code != http.StatusOK {
		t.Fatalf("GET / = %d", got.Code)
	}
	if got := serve(proxy, http.MethodGet, host, "/admin"); got.Code != http.StatusForbidden || !strings.Contains(got.Body.String(), "sign in first") {
		t.Fatalf("GET /admin = %d %q, want the app's own 403", got.Code, got.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(hosts) != 2 || hosts[0] != host || hosts[1] != host {
		t.Fatalf("hosts the service saw = %v, want the name twice and no retry", hosts)
	}
}

// The mark is per route name: a front desk that refused one name of a wildcard route still gets the other names as
// they are, and a refused service that is used keeps its mark, a request with a body included.
func TestGatewayLocalHostMarkIsPerNameAndRenewedByUse(t *testing.T) {
	var mu sync.Mutex
	var hosts []string
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hosts = append(hosts, r.Host)
		mu.Unlock()
		if strings.HasPrefix(r.Host, "3000.") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, viteRefusal)
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer origin.Close()
	_, portText, _ := net.SplitHostPort(origin.Listener.Addr().String())
	port, _ := net.LookupPort("tcp", portText)
	refused, other := "3000.studio."+testBrowserDomain, "4000.studio."+testBrowserDomain
	address := netip.MustParseAddr("127.0.0.1")
	proxy, err := NewProxy(ProxyConfig{Domain: testBrowserDomain, DialContext: (&net.Dialer{}).DialContext,
		Routes: map[string]BrowserRoute{refused: {Address: address, Port: port, MachineID: "m1"}, other: {Address: address, Port: port, MachineID: "m1"}}})
	if err != nil {
		t.Fatal(err)
	}
	serve(proxy, http.MethodGet, refused, "/")
	if got := serve(proxy, http.MethodGet, other, "/"); got.Code != http.StatusOK {
		t.Fatalf("other name = %d", got.Code)
	}
	mu.Lock()
	if last := hosts[len(hosts)-1]; last != other {
		t.Fatalf("the other name was sent Host %q, want %q", last, other)
	}
	mu.Unlock()

	key := refused + " " + net.JoinHostPort(address.String(), portText)
	proxy.localHostMu.Lock()
	proxy.localHost[key] = time.Now().Add(time.Second) // about to expire
	proxy.localHostMu.Unlock()
	serve(proxy, http.MethodGet, refused, "/")
	proxy.localHostMu.Lock()
	renewed := proxy.localHost[key].After(time.Now().Add(localHostTTL / 2))
	proxy.localHostMu.Unlock()
	if !renewed {
		t.Fatal("using the service did not renew its mark")
	}

	// The address now belongs to another machine: nothing learned about the old one carries over.
	routes := map[string]BrowserRoute{refused: {Address: address, Port: port, MachineID: "m2"}, other: {Address: address, Port: port, MachineID: "m2"}}
	if err := proxy.SetRoutes(routes, nil); err != nil {
		t.Fatal(err)
	}
	proxy.localHostMu.Lock()
	left := len(proxy.localHost)
	proxy.localHostMu.Unlock()
	if left != 0 {
		t.Fatalf("%d marks survived a machine change", left)
	}
}

// A refusal behind compression middleware is recognised, and the browser's own Origin follows the Host while another
// site's Origin stays as sent (webpack-dev-server checks Origin on its websocket).
func TestGatewayReadsGzippedRefusalsAndMovesOnlyItsOwnOrigin(t *testing.T) {
	var mu sync.Mutex
	var origins []string
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		origins = append(origins, r.Header.Get("Origin"))
		mu.Unlock()
		if name, _, _ := net.SplitHostPort(r.Host); name != "localhost" {
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusBadRequest)
			zipped := gzip.NewWriter(w)
			_, _ = io.WriteString(zipped, "<html><title>DisallowedHost</title>Invalid HTTP_HOST header: 'x'.</html>")
			_ = zipped.Close()
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer origin.Close()
	_, portText, _ := net.SplitHostPort(origin.Listener.Addr().String())
	port, _ := net.LookupPort("tcp", portText)
	host := "3000.studio." + testBrowserDomain
	proxy, err := NewProxy(ProxyConfig{Domain: testBrowserDomain, DialContext: (&net.Dialer{}).DialContext,
		Routes: map[string]BrowserRoute{host: {Address: netip.MustParseAddr("127.0.0.1"), Port: port}}})
	if err != nil {
		t.Fatal(err)
	}
	send := func(originHeader string) {
		request := httptest.NewRequest(http.MethodGet, "http://"+host+"/", nil)
		request.Header.Set("Origin", originHeader)
		recorder := httptest.NewRecorder()
		proxy.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET with Origin %s = %d %q", originHeader, recorder.Code, recorder.Body.String())
		}
	}
	send("https://" + host) // refused (gzipped), learned, sent again with the Origin of localhost
	send("https://evil.example.test")
	mu.Lock()
	defer mu.Unlock()
	want := []string{"https://" + host, "http://localhost:" + portText, "https://evil.example.test"}
	if strings.Join(origins, " ") != strings.Join(want, " ") {
		t.Fatalf("Origins the service saw = %v, want %v", origins, want)
	}
}

// An app that was sent localhost and redirects to its own URL under that name is still caught as a redirect loop.
func TestGatewayDetectsARedirectLoopOfAServiceSentLocalhost(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if name, _, _ := net.SplitHostPort(r.Host); name != "localhost" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, viteRefusal)
			return
		}
		w.Header().Set("Location", "https://"+r.Host+"/loop")
		w.WriteHeader(http.StatusFound)
	}))
	defer origin.Close()
	_, portText, _ := net.SplitHostPort(origin.Listener.Addr().String())
	port, _ := net.LookupPort("tcp", portText)
	host := "3000.studio." + testBrowserDomain
	proxy, err := NewProxy(ProxyConfig{Domain: testBrowserDomain, DialContext: (&net.Dialer{}).DialContext,
		Routes: map[string]BrowserRoute{host: {Address: netip.MustParseAddr("127.0.0.1"), Port: port}}})
	if err != nil {
		t.Fatal(err)
	}
	got := serve(proxy, http.MethodGet, host, "/loop")
	if got.Code != http.StatusBadGateway || got.Header().Get("X-Paperboat-Error") != "origin_redirect_loop" {
		t.Fatalf("GET /loop = %d, X-Paperboat-Error %q", got.Code, got.Header().Get("X-Paperboat-Error"))
	}
}
