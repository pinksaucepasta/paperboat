package splitdns

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
)

// machinesDialer is two machines behind one service address: each dial goes to the machine of the route the request
// matched, as the laptop and phone dials do.
func machinesDialer(t *testing.T, secure bool) (func(context.Context, string, string) (net.Conn, error), *atomic.Int64) {
	t.Helper()
	machines := map[string]*httptest.Server{}
	for _, name := range []string{"machine_a", "machine_b"} {
		reply := name
		handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, reply) })
		if secure {
			machines[name] = httptest.NewTLSServer(handler)
		} else {
			machines[name] = httptest.NewServer(handler)
		}
		t.Cleanup(machines[name].Close)
	}
	dials := &atomic.Int64{}
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		route, ok := MatchedRoute(ctx)
		machine := route.MachineID
		if !ok || machines[machine] == nil {
			return nil, errors.New("dial without a matched route")
		}
		dials.Add(1)
		return (&net.Dialer{}).DialContext(ctx, network, machines[machine].Listener.Addr().String())
	}, dials
}

// The service pools are keyed by address and port. When an address starts leading to another machine, no connection
// made toward the old one may carry a request again (phone gateway review, 2026-12-15).
func TestRouteChangeNeverReusesAConnectionToTheOldMachine(t *testing.T) {
	dial, dials := machinesDialer(t, false)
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
	if got := get(); got != "machine_a" || dials.Load() != 1 {
		t.Fatalf("same route: reached %q with %d dials; want machine_a on the kept connection", got, dials.Load())
	}
	if err := proxy.SetRoutes(map[string]BrowserRoute{host: {Address: address, Port: 8000, MachineID: "machine_b"}}, nil); err != nil {
		t.Fatal(err)
	}
	if got := get(); got != "machine_b" {
		t.Fatalf("after the address moved, the request reached %q over a kept connection", got)
	}
	if !addressesMoved(map[string]BrowserRoute{host: {Address: address, MachineID: "machine_b"}}, nil) {
		t.Fatal("an address that left the routes did not retire the pools")
	}
}

// While routes flip one address between two machines, a request that started and ended inside one route generation
// is answered by that generation's machine: never by a connection dialed, or kept, for the other one.
func TestConcurrentRouteChangesNeverCrossMachines(t *testing.T) {
	for _, secure := range []bool{false, true} {
		name := map[bool]string{false: "http", true: "https"}[secure]
		t.Run(name, func(t *testing.T) {
			dial, _ := machinesDialer(t, secure)
			address := netip.MustParseAddr("127.100.1.2")
			host := "8000.laptop." + testBrowserDomain
			routes := func(machine string) map[string]BrowserRoute {
				return map[string]BrowserRoute{host: {Address: address, Port: 8000, MachineID: machine, HTTPS: secure}}
			}
			proxy, err := NewProxy(ProxyConfig{Domain: testBrowserDomain, DialContext: dial, Routes: routes("machine_a")})
			if err != nil {
				t.Fatal(err)
			}
			var epoch atomic.Int64 // even: settled on machines[epoch/2%2]; odd: routes changing
			owner := [2]string{"machine_a", "machine_b"}
			stop := make(chan struct{})
			var wg sync.WaitGroup
			var crossed atomic.Int64
			for range 4 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for {
						select {
						case <-stop:
							return
						default:
						}
						before := epoch.Load()
						w := httptest.NewRecorder()
						proxy.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://"+host+"/", nil))
						if before%2 == 0 && epoch.Load() == before && w.Code == http.StatusOK && w.Body.String() != owner[before/2%2] {
							crossed.Add(1)
						}
					}
				}()
			}
			for i := 1; i <= 200; i++ {
				epoch.Add(1)
				if err := proxy.SetRoutes(routes(owner[i%2]), nil); err != nil {
					t.Fatal(err)
				}
				epoch.Add(1)
				for range 3 { // settled traffic, on connections the workers may have opened during the change
					w := httptest.NewRecorder()
					proxy.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://"+host+"/", nil))
					if w.Code != http.StatusOK || w.Body.String() != owner[i%2] {
						crossed.Add(1)
					}
				}
			}
			close(stop)
			wg.Wait()
			_ = proxy.Stop(context.Background())
			if n := crossed.Load(); n != 0 {
				t.Fatalf("%d requests were answered by the machine their route did not name", n)
			}
		})
	}
}
