package splitdns

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"testing"
)

// The service pools are keyed by address and port. When an address starts leading to another machine, no connection
// made toward the old one may carry a request again (phone gateway review, 2026-12-15).
func TestRouteChangeNeverReusesAConnectionToTheOldMachine(t *testing.T) {
	machines := map[string]*httptest.Server{}
	for _, name := range []string{"machine_a", "machine_b"} {
		reply := name
		machines[name] = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, reply) }))
		t.Cleanup(machines[name].Close)
	}
	var mu sync.Mutex
	owner := "machine_a" // which machine the address leads to now, as the peer layer would dial it
	dials := 0
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		mu.Lock()
		target := machines[owner].Listener.Addr().String()
		dials++
		mu.Unlock()
		return (&net.Dialer{}).DialContext(ctx, network, target)
	}
	address := netip.MustParseAddr("127.100.1.2")
	host := "8000.laptop." + testBrowserDomain
	proxy, err := NewProxy(ProxyConfig{Domain: testBrowserDomain, DialContext: dial,
		Routes: map[string]BrowserRoute{host: {Address: address, Port: 8000, MachineID: "machine_a"}}})
	if err != nil {
		t.Fatal(err)
	}
	get := func() string {
		w := httptest.NewRecorder()
		proxy.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://"+host+"/", nil))
		return w.Body.String()
	}
	if got := get(); got != "machine_a" {
		t.Fatalf("first request reached %q", got)
	}
	got := get()
	mu.Lock()
	dialed := dials
	mu.Unlock()
	if got != "machine_a" || dialed != 1 {
		t.Fatalf("same route: reached %q with %d dials; want machine_a on the kept connection", got, dialed)
	}
	mu.Lock()
	owner = "machine_b"
	mu.Unlock()
	if err := proxy.SetRoutes(map[string]BrowserRoute{host: {Address: address, Port: 8000, MachineID: "machine_b"}}, nil); err != nil {
		t.Fatal(err)
	}
	if got := get(); got != "machine_b" {
		t.Fatalf("after the address moved, the request reached %q over a kept connection", got)
	}
	// An address that leaves and comes back for another machine is a move too.
	if err := proxy.SetRoutes(nil, nil); err != nil {
		t.Fatal(err)
	}
	if !addressesMoved(map[string]BrowserRoute{host: {Address: address, MachineID: "machine_b"}}, nil) {
		t.Fatal("an address that left the routes did not retire the pools")
	}
}
