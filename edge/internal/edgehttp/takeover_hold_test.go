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
// grace: random names right after a deploy must not occupy the holds a real preview needs.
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
	shared := newSharedTLSListener(raw, &takedownAuthority{}, registry, func(string) bool { return false }, "", func(string) bool { return admitted.Load() }, nil, nil)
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
	shared := newSharedTLSListener(raw, &takedownAuthority{}, registry, func(string) bool { return false }, "", func(string) bool { return false }, nil, nil)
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
	routes := route.NewRegistry("preview.example.test", "runtime.example.test")
	policy, err := New(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test",
		MaxHeaderBytes: 4096, MaxBodyBytes: 4096, Routes: routes, RouteGrace: func() time.Duration { return 2 * time.Second }}, http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	release := make([]func(), 0, routeHoldPerName)
	for i := 0; i < routeHoldPerName; i++ {
		done, ok := policy.routeHolds.acquire("busy.preview.example.test", true)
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
	r := httptest.NewRequest("GET", "https://busy.preview.example.test/", nil)
	r.Host = "busy.preview.example.test"
	w := httptest.NewRecorder()
	start := time.Now()
	policy.ServeHTTP(w, r)
	if w.Code != 404 || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("a request past the hold bound: %d after %v, want 404 at once", w.Code, time.Since(start))
	}
}

// A name has no connection limit: 1,100 visitors from many addresses hold connections to one preview at once. One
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
	shared := newSharedTLSListener(raw, &takedownAuthority{}, registry, func(string) bool { return false }, "", func(string) bool { return true }, nil, nil)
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

// A name whose carrier is attached here waits for the server's slow first answer outside a takeover too; before, a
// far edge (12-03 us-west-1, authority=timeout after 2 s) answered the first visitor of a live preview with a 404.
// A second visitor arriving during that slow answer shares its fetch and waits too: before, it was told "denied" when
// the first visitor's 2 s bound ran out and got the 404 page (anvit 2026-12-14 07:40Z).
func TestSharedTLSAttachedCarrierWaitsForSlowAuthority(t *testing.T) {
	match, d := browserTestMatch()
	clientTLS, serverTLS, _, _, _ := task24Certificates(t, match.Host)
	clientTLS.ServerName = match.Host
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	defer registry.Close()
	var calls atomic.Int32
	controlServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) > 1 { // the warm-up answers at once, the new preview's forced refresh outlasts the 2 s bound
			select {
			case <-time.After(3 * time.Second):
			case <-r.Context().Done():
				return
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"complete": true, "decisions": []connectorprotocol.IngressDecision{}})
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
	open := connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: d.Binding.AccountID, TunnelID: d.Binding.TunnelID, ConnectorID: d.ConnectorID, SessionID: d.SessionID, ProcessGeneration: d.ProcessGeneration, Generation: d.ConfigGeneration, RouteID: d.Binding.RouteID, RequestID: "preview-authority", Kind: "http"}
	slow := func(ctx context.Context, host string) error {
		_, err := authority.ResolvePreview(ctx, "publication_slow", host, 1, open)
		return err
	}
	var admitted atomic.Bool
	time.AfterFunc(2500*time.Millisecond, func() { admitted.Store(true) })
	shared := newSharedTLSListener(raw, &takedownAuthority{}, registry, func(string) bool { return true }, "", func(string) bool { return admitted.Load() }, slow, nil)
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
	time.Sleep(300 * time.Millisecond) // the second visitor arrives while the first one's refresh is still running
	go visit()
	for i := 0; i < 2; i++ {
		if got := <-statuses; got != "204" {
			t.Fatalf("a visitor got %s, want 204 once the carrier's name is confirmed", got)
		}
	}
}

// A new preview's first visitor arrives when its carrier is attached here but the server's snapshot does not list its
// decision yet (the server lists it only after this edge reported the carrier): the fast answer without it is not a
// denial, dispatch waits for the decision. Before, authority=denied was final and both visitors got the 404 page, the
// second one from the remembered miss (anvit 2026-12-15 04:00Z).
func TestSharedTLSAttachedCarrierWaitsForUnpublishedDecision(t *testing.T) {
	const host = "new.preview.example.test"
	clientTLS, serverTLS, _, _, _ := task24Certificates(t, host)
	clientTLS.ServerName = host
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	defer registry.Close()
	d := publicTCPDecision(time.Now().UTC(), 443)
	d.Binding.Lifecycle, d.Binding.Protocol, d.Binding.OriginScheme, d.Binding.PathPrefix = connectorprotocol.TunnelEphemeral, "http", "http", "/"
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
	open := connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: d.Binding.AccountID, TunnelID: d.Binding.TunnelID, ConnectorID: d.ConnectorID, SessionID: d.SessionID, ProcessGeneration: d.ProcessGeneration, Generation: d.ConfigGeneration, RouteID: d.Binding.RouteID, RequestID: "preview-authority", Kind: "http"}
	resolve := func(ctx context.Context, host string) error {
		_, err := authority.ResolvePreview(ctx, d.Binding.PublicationID, host, d.Binding.RouteGeneration, open)
		return err
	}
	// The carrier is attached (the route matcher names the name); public previews are never admitted by it alone.
	shared := newSharedTLSListener(raw, authority, registry, func(string) bool { return true }, "", func(string) bool { return false }, resolve, nil)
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
	go visit()
	time.Sleep(300 * time.Millisecond) // the second visitor meets the first one's remembered miss
	go visit()
	for i := 0; i < 2; i++ {
		if got := <-statuses; got != "204" {
			t.Fatalf("a visitor got %s, want 204 once the decision is published", got)
		}
	}
	// The wait rechecks within its bound and backs off: a handful of control calls, not one per 50 ms poll.
	if got := calls.Load(); got > 8 {
		t.Fatalf("%d control calls in 1.5 s of waiting, want a handful (<= 8)", got)
	}
}

// A peer forwarding a visitor of a name whose carrier is attached here is not refused because the server's answer
// timed out: dispatch waits for it. Before, Admit refused and the forwarding edge answered 503 (12-03 anvit 17:36Z).
func TestSharedTLSAdmitTakesAttachedCarrierAfterAuthorityTimeout(t *testing.T) {
	match, _ := browserTestMatch()
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	defer registry.Close()
	slow := func(context.Context, string) error { return context.DeadlineExceeded }
	shared := newSharedTLSListener(raw, &takedownAuthority{}, registry, func(string) bool { return true }, "", func(string) bool { return false }, slow, nil)
	defer shared.Close()
	if err := shared.Admit(match.Host); err != nil {
		t.Fatalf("Admit after an authority timeout with the carrier here: %v, want taken", err)
	}
	pending := func(context.Context, string) error { return control.ErrPreviewPending }
	waiting := newSharedTLSListener(raw, &takedownAuthority{}, registry, func(string) bool { return true }, "", func(string) bool { return false }, pending, nil)
	defer waiting.Close()
	if err := waiting.Admit(match.Host); err != nil {
		t.Fatalf("Admit of an attached carrier whose decision is not published yet: %v, want taken", err)
	}
	denied := func(context.Context, string) error { return connectorprotocol.ErrIngressDenied }
	refusing := newSharedTLSListener(raw, &takedownAuthority{}, registry, func(string) bool { return true }, "", func(string) bool { return false }, denied, nil)
	defer refusing.Close()
	if err := refusing.Admit(match.Host); err == nil {
		t.Fatal("Admit took a name the server denied")
	}
}
