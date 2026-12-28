package splitdns

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
)

// serviceProxy routes the LAN service nas.home with dial standing in for DialService: it gets the port asked for.
func serviceProxy(t *testing.T, dial func(port string) (net.Conn, error)) *Proxy {
	t.Helper()
	service := netip.MustParseAddr("127.100.130.7")
	proxy, err := NewProxy(ProxyConfig{Domain: testBrowserDomain,
		Routes: map[string]BrowserRoute{"nas.home." + testBrowserDomain: {Address: service, Port: 80, MachineID: "m_home", ServiceID: "svc_nas"}},
		DialContext: func(_ context.Context, _, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil || host != service.String() {
				return nil, errors.New("not the service address")
			}
			return dial(port)
		}})
	if err != nil {
		t.Fatal(err)
	}
	return proxy
}

func serviceRequest(proxy *Proxy, host string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	proxy.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://"+host+"/", nil))
	return recorder
}

// A port the service never listed is reached in the browser as <port>.<service>.<machine>: the gateway dials that
// port of the service; the bare service name dials its default port.
func TestGatewayReachesAnUnlistedPortOfAService(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "nas ui") }))
	defer backend.Close()
	var dialed []string
	proxy := serviceProxy(t, func(port string) (net.Conn, error) {
		dialed = append(dialed, port)
		return net.Dial("tcp", backend.Listener.Addr().String())
	})
	for _, host := range []string{"8123.nas.home." + testBrowserDomain, "nas.home." + testBrowserDomain} {
		if got := serviceRequest(proxy, host); got.Code != http.StatusOK || got.Body.String() != "nas ui" {
			t.Fatalf("%s: %d %q", host, got.Code, got.Body.String())
		}
	}
	if strings.Join(dialed, ",") != "8123,80" {
		t.Fatalf("dialed ports %v", dialed)
	}
	for _, host := range []string{"8123.home." + testBrowserDomain + "x", "0.nas.home." + testBrowserDomain, "08123.nas.home." + testBrowserDomain, "8123.22.home." + testBrowserDomain, "8123.cam.home." + testBrowserDomain} {
		if _, ok := ResolveBrowserRoute(proxy.routes, host, testBrowserDomain); ok {
			t.Errorf("%s resolved", host)
		}
	}
	if ports, machine := proxy.machines["home."+testBrowserDomain]; !machine || len(ports) != 0 {
		t.Fatalf("a LAN service gives its machine a page and is no port of it: %v %v", ports, machine)
	}
}

// The page for a refused or failed service port says which reason it is and what to do (lanroute.Refusal).
func TestGatewaySaysWhyAServicePortDidNotOpen(t *testing.T) {
	for _, refusal := range []*lanroute.Refusal{
		{Err: lanroute.ErrNotAnswering, Message: "Nothing is answering on port 8123 of nas.home."},
		{Err: lanroute.ErrNoAccess, Message: "You do not have access to port 8123 of nas.home."},
		{Err: lanroute.ErrOffline, Message: "Paperboat could not connect to home."},
	} {
		proxy := serviceProxy(t, func(string) (net.Conn, error) { return nil, refusal })
		got := serviceRequest(proxy, "8123.nas.home."+testBrowserDomain)
		if got.Code != http.StatusBadGateway || !strings.Contains(got.Body.String(), refusal.Title()) || !strings.Contains(got.Body.String(), refusal.Message) {
			t.Fatalf("%v: %d %q", refusal.Err, got.Code, got.Body.String())
		}
	}
}
