package splitdns

import (
	"context"
	"crypto/tls"
	"github.com/pinksaucepasta/paperboat/cli/internal/testcert"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

func TestMachineProxyPreservesHostAndExactRoutes(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, r.Host) }))
	defer origin.Close()
	ca, err := testcert.New()
	if err != nil {
		t.Fatal(err)
	}
	base := "homelab." + testBrowserDomain
	fallback := BrowserRoute{Address: netip.MustParseAddr("127.0.0.1"), Port: 80}
	exact := BrowserRoute{Address: fallback.Address, Port: 8080}
	if _, err := NewProxy(ProxyConfig{Domain: testBrowserDomain, Routes: map[string]BrowserRoute{"*." + base: fallback}, DialContext: (&net.Dialer{}).DialContext}); err == nil {
		t.Fatal("proxy introduced an unregistered port")
	}
	routes := map[string]BrowserRoute{"*." + base: fallback, "80." + base: fallback, "8080." + base: exact, "fixed." + base: exact}
	p, err := NewProxy(ProxyConfig{Domain: testBrowserDomain, Routes: routes, DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", origin.Listener.Addr().String())
	}, IssueCertificate: func(_ context.Context, name string) (tls.Certificate, error) { return ca.TLS(name) }})
	if err != nil {
		t.Fatal(err)
	}
	defer p.transport.CloseIdleConnections()
	for _, app := range []string{"first", "second", "third"} {
		name := app + "." + base
		r := httptest.NewRequest("GET", "https://"+name+"/", nil)
		r.TLS = &tls.ConnectionState{ServerName: name}
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		if w.Code != 200 || w.Body.String() != name {
			t.Fatalf("Host routing: %d %s", w.Code, w.Body.String())
		}
		if _, err := p.GetCertificate(&tls.ClientHelloInfo{ServerName: name}); err != nil {
			t.Fatal(err)
		}
	}
	if len(p.routes) != 4 {
		t.Fatal("per-app route state")
	}
	for _, host := range []string{"8080." + base, "fixed." + base} {
		r, ok := ResolveBrowserRoute(p.routes, host, testBrowserDomain)
		if !ok || r.Port != 8080 {
			t.Fatal("exact priority")
		}
	}
	for _, name := range []string{"81." + base, "080." + base, "0." + base, "65536." + base, "foo.bar." + base, "app.other." + testBrowserDomain} {
		w := httptest.NewRecorder()
		p.ServeHTTP(w, httptest.NewRequest("GET", "http://"+name+"/", nil))
		if w.Code != 421 {
			t.Fatalf("forwarded %s", name)
		}
		if _, err := p.GetCertificate(&tls.ClientHelloInfo{ServerName: name}); err == nil {
			t.Fatalf("certificate for %s", name)
		}
	}
	r := httptest.NewRequest("GET", "https://first."+base+"/", nil)
	r.TLS = &tls.ConnectionState{ServerName: "second." + base}
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != 421 {
		t.Fatal("SNI mismatch admitted")
	}
	w = httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest("GET", "http://"+base+"/", nil))
	if w.Code != 200 {
		t.Fatal("machine index removed")
	}
}

// A name nobody published on a routed machine, such as a service just unpublished, opens a page that says so: with the
// certificate the machine already has, none for the name, and nothing dialed. A denied name gets the same page.
func TestUnpublishedServiceNameSaysSoInsteadOfATLSError(t *testing.T) {
	ca, err := testcert.New()
	if err != nil {
		t.Fatal(err)
	}
	base := "homelab." + testBrowserDomain
	routed := "8080." + base
	var issued []string
	p, err := NewProxy(ProxyConfig{Domain: testBrowserDomain, Routes: map[string]BrowserRoute{routed: {Address: netip.MustParseAddr("127.100.1.2"), Port: 8080}},
		DeniedHosts: map[string]bool{"secret." + base: true},
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			t.Error("dialed for a name nobody published")
			return nil, io.EOF
		}, IssueCertificate: func(_ context.Context, name string) (tls.Certificate, error) {
			issued = append(issued, name)
			return ca.TLS("*." + base)
		}})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"app." + base, "secret." + base} {
		if _, err := p.GetCertificate(&tls.ClientHelloInfo{ServerName: name}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		r := httptest.NewRequest("GET", "https://"+name+"/", nil)
		r.TLS = &tls.ConnectionState{ServerName: name}
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "Nothing is published here") {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if !slices.Equal(issued, []string{routed, routed}) {
		t.Fatalf("certificates asked for %v, want only the routed name's", issued)
	}
	// Still refused: a port nobody serves, a deeper name, and a machine this gateway does not route.
	for _, name := range []string{"81." + base, "a.app." + base, "app.other." + testBrowserDomain} {
		if _, err := p.GetCertificate(&tls.ClientHelloInfo{ServerName: name}); err == nil {
			t.Fatalf("certificate for %s", name)
		}
	}
}

// Every other domain is one more ending of the routed names while it is served: the service, the certificate and the
// page keep the name the browser asked for.
func TestProxyAnswersUnderEveryDomainWhileItIsServed(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, r.Host) }))
	defer origin.Close()
	ca, err := testcert.New()
	if err != nil {
		t.Fatal(err)
	}
	const own = "home.example.org"
	served, issued := []string{"lab.example.org", testBrowserDomain, own}, []string(nil)
	base := "homelab." + testBrowserDomain
	p, err := NewProxy(ProxyConfig{Domain: testBrowserDomain, Domains: func() []string { return served },
		Routes: map[string]BrowserRoute{"8080." + base: {Address: netip.MustParseAddr("127.0.0.1"), Port: 8080, MachineID: "m"}},
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", origin.Listener.Addr().String())
		}, IssueCertificate: func(_ context.Context, name string) (tls.Certificate, error) {
			issued = append(issued, name)
			return ca.TLS(name)
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.transport.CloseIdleConnections()
	get := func(name, sni string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "https://"+name+"/", nil)
		r.TLS = &tls.ConnectionState{ServerName: sni}
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		return w
	}
	app := "8080.homelab." + own
	if w := get(app, app); w.Code != http.StatusOK || w.Body.String() != app {
		t.Fatalf("service: %d %s", w.Code, w.Body.String())
	}
	if w := get(app, "8080."+base); w.Code != http.StatusMisdirectedRequest {
		t.Fatalf("a connection for the other ending: %d", w.Code)
	}
	if _, err := p.GetCertificate(&tls.ClientHelloInfo{ServerName: app}); err != nil || !slices.Equal(issued, []string{app}) {
		t.Fatalf("certificates asked for %q: %v", issued, err)
	}
	if page := get("homelab."+own, "homelab."+own); page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "https://"+app) || strings.Contains(page.Body.String(), base) {
		t.Fatalf("machine page: %d %s", page.Code, page.Body.String())
	}
	for _, name := range []string{own, "www." + own, "8080.other." + own} { // the domain itself and its other names are not Paperboat's
		if _, err := p.GetCertificate(&tls.ClientHelloInfo{ServerName: name}); err == nil {
			t.Errorf("certificate for %s", name)
		}
	}
	served = nil
	if _, err := p.GetCertificate(&tls.ClientHelloInfo{ServerName: app}); err == nil {
		t.Error("certificate after the domain was removed")
	}
	if w := get(app, app); w.Code != http.StatusMisdirectedRequest {
		t.Errorf("service after the domain was removed: %d", w.Code)
	}
}
