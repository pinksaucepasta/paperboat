package splitdns

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type reachTestErr struct{ stage, reach string }

func (e reachTestErr) Error() string           { return "dial failed" }
func (e reachTestErr) DiagnosticStage() string { return e.stage }
func (e reachTestErr) DiagnosticReach() string { return e.reach }

// pathConn is a dialed connection that knows how the machine is reached, as the app's and laptop's native dial does.
type pathConn struct {
	net.Conn
	path string
}

func (c pathConn) Path() string { return c.path }

// reachProxy is a proxy whose one machine "laptop" (id mch_1) dials through dial, counting the dials.
func reachProxy(t *testing.T, dial func(ctx context.Context) (net.Conn, error)) (*Proxy, *atomic.Int32) {
	t.Helper()
	var dials atomic.Int32
	proxy, err := NewProxy(ProxyConfig{Domain: testBrowserDomain,
		Routes: map[string]BrowserRoute{"3000.laptop." + testBrowserDomain: {Address: netip.MustParseAddr("127.100.1.2"), Port: 3000, MachineID: "mch_1"}},
		DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
			if machine, _ := RouteMachine(ctx); machine != "mch_1" || address != "127.100.1.2:3000" {
				t.Errorf("dial of %q for machine %q", address, machine)
			}
			dials.Add(1)
			return dial(ctx)
		}})
	if err != nil {
		t.Fatal(err)
	}
	return proxy, &dials
}

func okDial(path string) func(context.Context) (net.Conn, error) {
	return func(context.Context) (net.Conn, error) {
		client, server := net.Pipe()
		_ = server.Close()
		return pathConn{client, path}, nil
	}
}

func machinePage(t *testing.T, proxy *Proxy, query string) string {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "http://laptop."+testBrowserDomain+"/"+query, nil)
	recorder := httptest.NewRecorder()
	proxy.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("machine page status %d", recorder.Code)
	}
	return recorder.Body.String()
}

func TestMachinePageShowsThePathItReached(t *testing.T) {
	for path, want := range map[string]string{"direct": "Connected directly.", "regional_relay": "Connected through a relay.", "peer_relay": "Connected through a relay.", "unknown": "Connected."} {
		proxy, _ := reachProxy(t, okDial(path))
		body := machinePage(t, proxy, "")
		if !strings.Contains(body, want) || strings.Contains(body, "Retry") || !strings.Contains(body, "Port 3000") {
			t.Errorf("path %s: page lacks %q or lists no port:\n%s", path, want, body)
		}
	}
}

func TestMachinePageNamesEachFailureStepAndStillListsPorts(t *testing.T) {
	for _, tc := range []struct {
		err  reachTestErr
		want string
	}{
		{reachTestErr{"grant_issue", "grant_refused"}, "The access grant for this machine was refused."},
		{reachTestErr{"peer_connect", "not_in_network"}, "This machine isn&#39;t in your private network."},
		{reachTestErr{"peer_connect", "no_path"}, "There is no direct or relay path to the machine."},
		{reachTestErr{"peer_connect", "timeout"}, "The connection timed out."},
		{reachTestErr{"peer_connect", ""}, "Paperboat could not connect to the machine."},
	} {
		proxy, _ := reachProxy(t, func(context.Context) (net.Conn, error) { return nil, tc.err })
		body := machinePage(t, proxy, "")
		for _, want := range []string{"Can&#39;t reach laptop right now", tc.want, `<a class="retry" href="?retry=1">Retry</a>`, `href="https://3000.laptop.` + testBrowserDomain + `/"`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: page lacks %q:\n%s", tc.err.reach, want, body)
			}
		}
	}
}

// A machine that answered but has nothing listening on the port is reachable: only the service failed.
func TestMachinePageCountsAStoppedServiceAsReached(t *testing.T) {
	proxy, _ := reachProxy(t, func(context.Context) (net.Conn, error) { return nil, reachTestErr{stage: "target_connect"} })
	if body := machinePage(t, proxy, ""); !strings.Contains(body, "Connected.") || strings.Contains(body, "Can&#39;t reach") {
		t.Fatalf("a stopped service made the machine unreachable:\n%s", body)
	}
}

func TestMachinePageReusesTheResultUntilRetry(t *testing.T) {
	proxy, dials := reachProxy(t, okDial("direct"))
	machinePage(t, proxy, "")
	machinePage(t, proxy, "")
	if got := dials.Load(); got != 1 {
		t.Fatalf("%d dials for two loads; want the cached result", got)
	}
	machinePage(t, proxy, "?retry=1")
	if got := dials.Load(); got != 2 {
		t.Fatalf("%d dials after Retry; want Retry to check again", got)
	}
	machinePage(t, proxy, "")
	if got := dials.Load(); got != 2 {
		t.Fatalf("%d dials; want the Retry result reused", got)
	}
}

func TestMachinePageLoadsShareOneDial(t *testing.T) {
	release := make(chan struct{})
	proxy, dials := reachProxy(t, func(context.Context) (net.Conn, error) { <-release; return okDial("direct")(nil) })
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); machinePage(t, proxy, "") }()
	}
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()
	if got := dials.Load(); got != 1 {
		t.Fatalf("%d dials for 8 concurrent loads; want 1", got)
	}
}

// A dial that never answers, even one that ignores its context, ends the page within the bound.
func TestMachinePageEndsWhenTheDialNeverAnswers(t *testing.T) {
	old := reachBound
	reachBound = 200 * time.Millisecond
	defer func() { reachBound = old }()
	never := make(chan struct{})
	defer close(never)
	proxy, _ := reachProxy(t, func(context.Context) (net.Conn, error) { <-never; return nil, nil })
	start := time.Now()
	body := machinePage(t, proxy, "")
	if time.Since(start) > 2*time.Second || !strings.Contains(body, "The connection timed out.") || !strings.Contains(body, "Retry") {
		t.Fatalf("page after %v:\n%s", time.Since(start), body)
	}
}
