package edgehttp

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

func TestHoldSetBoundsOverallPerNameAndKeepsAReserve(t *testing.T) {
	h := newHoldSet(10, 3, 4)
	var releases []func()
	take := func(name string, known bool) bool {
		release, ok := h.acquire(name, known)
		if ok {
			releases = append(releases, release)
		}
		return ok
	}
	for i := 0; i < 3; i++ {
		if !take("a.example.test", false) {
			t.Fatalf("hold %d of one name refused below the per-name bound", i)
		}
	}
	if take("a.example.test", false) || take("a.example.test", true) {
		t.Fatal("a fourth hold on one name was granted")
	}
	// Unknown names stop at max - reserve = 6 in all; the rest is for known names.
	for _, name := range []string{"b.example.test", "c.example.test"} {
		for i := 0; i < 3; i++ {
			if want := name == "b.example.test"; take(name, false) != want {
				t.Fatalf("unknown hold on %s: want granted=%v", name, want)
			}
		}
	}
	if take("d.example.test", false) {
		t.Fatal("unknown names took the reserve")
	}
	for i := 0; i < 4; i++ {
		if !take("known"+string(rune('a'+i))+".example.test", true) {
			t.Fatalf("known hold %d refused although the reserve is free", i)
		}
	}
	if take("known.example.test", true) {
		t.Fatal("holds exceeded the overall bound")
	}
	for _, release := range releases {
		release()
	}
	if h.total != 0 || len(h.names) != 0 {
		t.Fatalf("holds left after release: %d %v", h.total, h.names)
	}
}

// A name that cannot be ours (not under our domains, not in the snapshot) is answered at once, never held for the
// grace: random names right after a deploy must not occupy the holds a real temporary tunnel needs.
func TestSharedTLSNameThatCannotBeOursIsNotHeld(t *testing.T) {
	match, _ := browserTestMatch()
	clientTLS, serverTLS, _, _, _ := task24Certificates(t, match.Host)
	clientTLS.ServerName = match.Host
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	defer registry.Close()
	var admitted atomic.Bool
	time.AfterFunc(700*time.Millisecond, func() { admitted.Store(true) })
	shared := newSharedTLSListener(raw, &takedownAuthority{}, registry, func(string) bool { return false }, "", func(string) bool { return admitted.Load() }, nil)
	shared.ServeUnknownNamesWithPage(serverTLS)
	shared.routeGrace = func() time.Duration { return 5 * time.Second }
	shared.holdableName = func(string) bool { return false }
	server := &http.Server{TLSConfig: serverTLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })}
	defer server.Close()
	go server.ServeTLS(shared, "", "")
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: clientTLS, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", raw.Addr().String())
	}}}
	start := time.Now()
	response, err := client.Get("https://" + match.Host + "/")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound || time.Since(start) > 400*time.Millisecond {
		t.Fatalf("status %d after %v, want 404 at once", response.StatusCode, time.Since(start))
	}
}

// A client that leaves while its name is held ends the hold at once; before, the connection kept polling the
// control plane for the whole grace.
func TestSharedTLSHoldEndsWhenTheClientLeaves(t *testing.T) {
	match, _ := browserTestMatch()
	clientTLS, serverTLS, _, _, _ := task24Certificates(t, match.Host)
	clientTLS.ServerName = match.Host
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	defer registry.Close()
	shared := newSharedTLSListener(raw, &takedownAuthority{}, registry, func(string) bool { return false }, "", func(string) bool { return false }, nil)
	defer shared.Close()
	shared.ServeUnknownNamesWithPage(serverTLS)
	shared.routeGrace = func() time.Duration { return time.Minute }
	shared.holdableName = func(string) bool { return true }
	conn, err := net.Dial("tcp", raw.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = tls.Client(conn, clientTLS).Handshake() }()
	held := func() int { shared.held.mu.Lock(); defer shared.held.mu.Unlock(); return shared.held.total }
	waitFor := func(want int, what string) {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Second); held() != want; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: %d holds, want %d", what, held(), want)
			}
		}
	}
	waitFor(1, "the name is held while the client waits")
	_ = conn.Close()
	waitFor(0, "the client left")
}

// The HTTP-layer hold is bounded too: past the per-host bound a request is answered 404 at once, and the held ones
// are served when their route attaches.
func TestHTTPRouteHoldIsBounded(t *testing.T) {
	routes := route.NewRegistry("runtime.example.test")
	policy, err := New(Config{TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test",
		MaxHeaderBytes: 4096, MaxBodyBytes: 4096, Routes: routes, RouteGrace: func() time.Duration { return 2 * time.Second }}, http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	release := make([]func(), 0, routeHoldPerName)
	for i := 0; i < routeHoldPerName; i++ {
		done, ok := policy.routeHolds.acquire("busy.tunnels.example.test", true)
		if !ok {
			t.Fatalf("hold %d refused below the bound", i)
		}
		release = append(release, done)
	}
	defer func() {
		for _, done := range release {
			done()
		}
	}()
	r := httptest.NewRequest("GET", "https://busy.tunnels.example.test/", nil)
	r.Host = "busy.tunnels.example.test"
	w := httptest.NewRecorder()
	start := time.Now()
	policy.ServeHTTP(w, r)
	if w.Code != 404 || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("a request past the hold bound: %d after %v, want 404 at once", w.Code, time.Since(start))
	}
}

// A name has no connection limit: 1,100 visitors from many addresses hold connections to one temporary tunnel at once. One
// address is still bounded by its handshake rate.
func TestSharedTLSNameHasNoConnectionLimit(t *testing.T) {
	match, _ := browserTestMatch()
	clientTLS, serverTLS, _, _, _ := task24Certificates(t, match.Host)
	clientTLS.ServerName = match.Host
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	defer registry.Close()
	shared := newSharedTLSListener(raw, &takedownAuthority{}, registry, func(string) bool { return false }, "", func(string) bool { return true }, nil)
	server := &http.Server{TLSConfig: serverTLS, Handler: http.NotFoundHandler()}
	defer server.Close()
	go server.ServeTLS(shared, "", "")
	dial := func(source net.IP) error {
		dialer := &net.Dialer{Timeout: 5 * time.Second, LocalAddr: &net.TCPAddr{IP: source}}
		conn, err := tls.DialWithDialer(dialer, "tcp", raw.Addr().String(), clientTLS)
		if err == nil {
			t.Cleanup(func() { _ = conn.Close() })
		}
		return err
	}
	for i := range 1100 {
		if err := dial(net.IPv4(127, 0, 1, byte(1+i/25))); err != nil {
			t.Fatalf("visitor %d of one name refused: %v", i+1, err)
		}
	}
	for range 20 * int(addressHandshakeRate.Burst) {
		if dial(net.IPv4(127, 0, 2, 1)) != nil {
			return
		}
	}
	t.Fatal("a flood from one address was never refused")
}

// A routed name whose carrier is not admitted yet waits and is then served; an unknown name is refused at once.
func TestSharedTLSListenerWaitsForARoutedNamesCarrier(t *testing.T) {
	match, _ := browserTestMatch()
	clientTLS, serverTLS, _, _, _ := task24Certificates(t, match.Host)
	clientTLS.ServerName = match.Host
	for name, routed := range map[string]bool{"routed": true, "unknown": false} {
		t.Run(name, func(t *testing.T) {
			raw, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
			defer registry.Close()
			var admitted atomic.Bool
			time.AfterFunc(2500*time.Millisecond, func() { admitted.Store(true) }) // after the 2 s dispatch bound
			shared := newSharedTLSListener(raw, &takedownAuthority{}, registry, func(string) bool { return routed }, "", func(string) bool { return routed && admitted.Load() }, nil)
			shared.ServeUnknownNamesWithPage(serverTLS)
			shared.routeGrace = func() time.Duration { return 0 }
			server := &http.Server{TLSConfig: serverTLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })}
			defer server.Close()
			go server.ServeTLS(shared, "", "")
			statuses := make(chan string, 2)
			visit := func() {
				client := &http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{TLSClientConfig: clientTLS, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "tcp", raw.Addr().String())
				}}}
				response, err := client.Get("https://" + match.Host + "/")
				if err != nil {
					statuses <- err.Error()
					return
				}
				response.Body.Close()
				statuses <- strconv.Itoa(response.StatusCode)
			}
			go visit()
			time.Sleep(300 * time.Millisecond) // the second visitor arrives while the first is held
			go visit()
			want := map[bool]string{true: "204", false: "404"}[routed]
			for i := 0; i < 2; i++ {
				if got := <-statuses; got != want {
					t.Fatalf("a visitor got %s, want %s", got, want)
				}
			}
		})
	}
}

// A new temporary tunnel's first visitor arrives when its carrier is attached here but the server's snapshot does not list its
// decision yet (the server lists it only after this edge reported the carrier): the fast answer without it is not a
// denial, dispatch waits for the decision. Before, authority=denied was final and both visitors got the 404 page, the
// second one from the remembered miss (anvit 2026-12-15 04:00Z).
func TestSharedTLSAttachedCarrierWaitsForUnpublishedDecision(t *testing.T) {
	const host = "new.tunnels.example.test"
	clientTLS, serverTLS, _, _, _ := task24Certificates(t, host)
	clientTLS.ServerName = host
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	defer registry.Close()
	d := publicTCPDecision(time.Now().UTC(), 443)
	d.Binding.Protocol, d.Binding.OriginScheme, d.Binding.PathPrefix = "http", "http", "/"
	d.Binding.ListenerID, d.Binding.PublicPort, d.Binding.Hostname, d.Binding.PublicationID = "", 0, host, "publication_new"
	published := time.Now().Add(1500 * time.Millisecond)
	var calls atomic.Int32
	controlServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		decisions := []connectorprotocol.IngressDecision{}
		if time.Now().After(published) {
			decisions = append(decisions, d)
		}
		json.NewEncoder(w).Encode(map[string]any{"complete": true, "decisions": decisions})
	}))
	defer controlServer.Close()
	controlClient, err := control.NewHTTPClient(control.HTTPConfig{BaseURL: controlServer.URL, Client: controlServer.Client(), Credential: strings.Repeat("x", 32), Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	authority := &control.IngressAuthority{Client: controlClient, NodeID: d.EdgeNodeID, ProcessEpoch: d.EdgeProcessEpoch}
	if _, err := authority.Snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	// The carrier is attached (the route matcher names the name); public temporary tunnels are never admitted by it alone.
	shared := newSharedTLSListener(raw, authority, registry, func(string) bool { return true }, "", func(string) bool { return false }, nil)
	shared.ServeUnknownNamesWithPage(serverTLS)
	shared.routeGrace = func() time.Duration { return 0 }
	server := &http.Server{TLSConfig: serverTLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })}
	defer server.Close()
	go server.ServeTLS(shared, "", "")
	statuses := make(chan string, 2)
	visit := func() {
		client := &http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{TLSClientConfig: clientTLS, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", raw.Addr().String())
		}}}
		response, err := client.Get("https://" + host + "/")
		if err != nil {
			statuses <- err.Error()
			return
		}
		response.Body.Close()
		statuses <- strconv.Itoa(response.StatusCode)
	}
	began := time.Now()
	go visit()
	time.Sleep(300 * time.Millisecond) // the second visitor meets the first one's remembered miss
	go visit()
	for i := 0; i < 2; i++ {
		if got := <-statuses; got != "204" {
			t.Fatalf("a visitor got %s, want 204 once the decision is published", got)
		}
	}
	// The edge asked the server again: not left to the next regular read, 5 s away.
	if took := time.Since(began); took > 4*time.Second {
		t.Fatalf("served after %s, want about a second after the decision is published", took)
	}
	// The wait rechecks within its bound and backs off: a handful of control calls, not one per 50 ms poll.
	if got := calls.Load(); got > 8 {
		t.Fatalf("%d control calls in 1.5 s of waiting, want a handful (<= 8)", got)
	}
}

// slowAuthority does not answer a question asked again before the asker gives up.
type slowAuthority struct{ noDecisions }

func (slowAuthority) RefreshForHost(ctx context.Context, _ string) ([]connectorprotocol.IngressDecision, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// A peer forwards a visitor of a name whose route is here without a decision. The server is asked once more: a decision
// or no answer in time takes the visitor (12-03 anvit 17:36Z: a timed-out answer gave the visitor a 503), an answer
// without a decision refuses, so the peer tries the next holder instead of leaving the visitor waiting here.
func TestSharedTLSAdmitAsksOnceForARouteWithoutDecision(t *testing.T) {
	const host = "app.tunnels.example.test"
	registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	defer registry.Close()
	never := &lateDecisionAuthority{host: host, after: 1 << 30}
	for name, test := range map[string]struct {
		authority PublicTCPAuthority
		attached  bool
		taken     bool
	}{
		"the answer has the decision": {refreshOnlyAuthority{server: &lateDecisionAuthority{host: host}}, true, true},
		"the answer comes too late":   {slowAuthority{}, true, true},
		"the answer has no decision":  {refreshOnlyAuthority{server: never}, true, false},
		"no route here":               {refreshOnlyAuthority{server: &lateDecisionAuthority{host: host}}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			l := prepareSharedTLSListener(nil, test.authority, registry, func(string) bool { return test.attached }, "", func(string) bool { return false }, nil)
			defer l.cancel()
			if err := l.Admit(host); (err == nil) != test.taken {
				t.Fatalf("Admit = %v, want taken %v", err, test.taken)
			}
		})
	}
	if asked := never.snapshots.Load(); asked != 1 {
		t.Fatalf("a refused visitor cost %d questions to the server, want 1", asked)
	}
}
