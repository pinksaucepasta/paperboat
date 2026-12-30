package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

func TestIngressAuthoritySelectsExactMatchedAlias(t *testing.T) {
	now := time.Now().UTC()
	decision := ingressAuthorityTestDecision(now)
	managed := decision
	managed.Binding.Hostname = "managed.paperboat.test"
	authority := &IngressAuthority{Client: &HTTPClient{}, NodeID: decision.EdgeNodeID, ProcessEpoch: decision.EdgeProcessEpoch, fetched: now, decisions: []connectorprotocol.IngressDecision{managed, decision}}
	rule := route.RouteRule{RouteID: decision.Binding.RouteID, TunnelID: decision.Binding.TunnelID, AccountID: decision.Binding.AccountID, ConnectorID: decision.ConnectorID, ConnectorSessionID: decision.SessionID, ConnectorProcessGeneration: decision.ProcessGeneration, ConfigGeneration: decision.ConfigGeneration, AssignmentGeneration: decision.AssignmentGeneration, RouteGeneration: decision.Binding.RouteGeneration, AccessMode: decision.Binding.Audience, ViewerPolicyGeneration: decision.PolicyGeneration, Hostname: decision.Binding.Hostname}
	got, err := authority.Resolve(context.Background(), rule)
	if err != nil || got.Binding.Hostname != rule.Hostname {
		t.Fatalf("matched alias not selected: hostname=%s err=%v", got.Binding.Hostname, err)
	}
	rule.Hostname = "unpublished.customer.test"
	if _, err := authority.Resolve(context.Background(), rule); !errors.Is(err, connectorprotocol.ErrIngressDenied) {
		t.Fatalf("unpublished alias accepted: %v", err)
	}
}

// A wildcard's decision serves every name one label under it, except one with a decision of its own or one taken down.
func TestIngressAuthorityServesNamesUnderAWildcard(t *testing.T) {
	now := time.Now().UTC()
	wild := ingressAuthorityTestDecision(now)
	wild.Binding.Hostname = "*.home.customer.test"
	own := wild
	own.Binding.Hostname, own.Binding.RouteID = "own.home.customer.test", "route_02"
	for _, started := range []bool{false, true} {
		authority := &IngressAuthority{Client: &HTTPClient{}, NodeID: wild.EdgeNodeID, ProcessEpoch: wild.EdgeProcessEpoch, fetched: now, decisions: []connectorprotocol.IngressDecision{wild, own}, blocked: map[string]bool{"down.home.customer.test": false}}
		if started {
			authority.stop = func() {}
			authority.indexDecisionsLocked()
		}
		for host, want := range map[string]string{"app.home.customer.test": "route_01", "own.home.customer.test": "route_02", "home.customer.test": "", "a.b.home.customer.test": ""} {
			got, err := authority.SnapshotForHost(t.Context(), host)
			if err != nil || want == "" && len(got) != 0 || want != "" && (len(got) != 1 || got[0].Binding.RouteID != want) {
				t.Errorf("started %v: %s has %+v, %v; want %q", started, host, got, err, want)
			}
		}
		rule := route.RouteRule{RouteID: wild.Binding.RouteID, TunnelID: wild.Binding.TunnelID, AccountID: wild.Binding.AccountID, ConnectorID: wild.ConnectorID, ConnectorSessionID: wild.SessionID, ConnectorProcessGeneration: wild.ProcessGeneration, ConfigGeneration: wild.ConfigGeneration, AssignmentGeneration: wild.AssignmentGeneration, RouteGeneration: wild.Binding.RouteGeneration, AccessMode: wild.Binding.Audience, ViewerPolicyGeneration: wild.PolicyGeneration, WildcardSuffix: "home.customer.test", Hostname: "app.home.customer.test"}
		if got, err := authority.Resolve(t.Context(), rule); err != nil || got.Binding.Hostname != wild.Binding.Hostname {
			t.Errorf("started %v: a name under the wildcard: %+v, %v", started, got.Binding, err)
		}
		rule.Hostname = "down.home.customer.test"
		if _, err := authority.Resolve(t.Context(), rule); !errors.Is(err, connectorprotocol.ErrPublicationBlocked) {
			t.Errorf("started %v: a name taken down is served by the wildcard: %v", started, err)
		}
	}
}

func ingressAuthorityTestDecision(now time.Time) connectorprotocol.IngressDecision {
	return connectorprotocol.IngressDecision{Binding: connectorprotocol.IngressBinding{EnvironmentID: "environment_01", AccountID: "account_01", TunnelID: "tunnel_01", ResourceGeneration: 1, RouteID: "route_01", RouteGeneration: 1, TargetID: "target_01", TargetGeneration: 1, HostID: "host_01", InstallationGeneration: 1, Audience: "public", ConnectionMethod: "edge", Protocol: "http", Hostname: "app.customer.test", PathPrefix: "/", OriginScheme: "http", OriginAddress: "127.0.0.1:8080", TLSVerification: "not_applicable", PublicationID: "publication_01", PublicationGeneration: 1}, DecisionID: "decision_01", PolicyGeneration: 1, EdgeNodeID: "edge_01", EdgeProcessEpoch: "epoch_0001", ConnectorID: "connector_01", SessionID: "session_live_01", ProcessGeneration: 1, ConfigGeneration: 7, AssignmentGeneration: 1, Action: "view", IssuedAt: now.Add(-time.Second), ExpiresAt: now.Add(9 * time.Second)}
}

func TestIngressAuthorityInvalidationRefreshesNewRouteAndFencesInFlightSnapshot(t *testing.T) {
	decision := ingressAuthorityTestDecision(time.Now().UTC())
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		decisions := []connectorprotocol.IngressDecision{}
		if n == 1 {
			close(started)
			<-release
		} else {
			decisions = append(decisions, decision)
		}
		json.NewEncoder(w).Encode(map[string]any{"complete": true, "decisions": decisions})
	}))
	defer server.Close()
	client, err := NewHTTPClient(HTTPConfig{BaseURL: server.URL, Client: server.Client(), Credential: strings.Repeat("x", 32), Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	authority := &IngressAuthority{Client: client, NodeID: decision.EdgeNodeID, ProcessEpoch: decision.EdgeProcessEpoch}
	snapshotDone := make(chan error, 1)
	go func() { _, err := authority.Snapshot(context.Background()); snapshotDone <- err }()
	<-started
	// Invalidation does not wait for the in-flight fetch, but that fetch (started before it) must
	// not satisfy it: the next reads fetch again and see the new route.
	authority.Invalidate()
	close(release)
	if err := <-snapshotDone; err != nil {
		t.Fatal(err)
	}
	rule := route.RouteRule{RouteID: decision.Binding.RouteID, TunnelID: decision.Binding.TunnelID, AccountID: decision.Binding.AccountID, ConnectorID: decision.ConnectorID, ConnectorSessionID: decision.SessionID, ConnectorProcessGeneration: decision.ProcessGeneration, ConfigGeneration: decision.ConfigGeneration, AssignmentGeneration: decision.AssignmentGeneration, RouteGeneration: decision.Binding.RouteGeneration, AccessMode: decision.Binding.Audience, ViewerPolicyGeneration: decision.PolicyGeneration, Hostname: decision.Binding.Hostname}
	var wait sync.WaitGroup
	for i := 0; i < 8; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			if _, err := authority.Resolve(context.Background(), rule); err != nil {
				t.Errorf("first promoted route request: %v", err)
			}
		}()
	}
	wait.Wait()
	if calls.Load() != 2 {
		t.Fatalf("refreshes=%d want 2", calls.Load())
	}
	rule.Hostname = "unpublished.customer.test"
	if _, err := authority.Resolve(context.Background(), rule); !errors.Is(err, connectorprotocol.ErrIngressDenied) {
		t.Fatalf("unknown alias: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatal("unknown alias triggered extra fetch")
	}
}

const (
	ingressReplyLatency  = 150 * time.Millisecond // a slow handshake/reply: the old 75 ms validity was gone before it arrived
	ingressFirstValidity = time.Second
)

func TestIngressAuthorityRefreshesDecisionBeforeCacheInterval(t *testing.T) {
	for _, outcome := range []string{"renewed", "withdrawn", "unavailable"} {
		t.Run(outcome, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				d := ingressAuthorityTestDecision(time.Now().UTC())
				decisions := []connectorprotocol.IngressDecision{d}
				if n == 1 {
					// Valid for far longer than the slowest reply a loaded runner can deliver (a 75 ms expiry
					// could pass before the first Snapshot returned); the test waits for it to pass below.
					d.ExpiresAt = time.Now().Add(ingressFirstValidity)
					decisions[0] = d
					time.Sleep(ingressReplyLatency)
				} else {
					switch outcome {
					case "withdrawn":
						decisions = nil
					case "unavailable":
						w.WriteHeader(503)
						return
					}
				}
				json.NewEncoder(w).Encode(map[string]any{"complete": true, "decisions": decisions})
			}))
			defer server.Close()
			client, err := NewHTTPClient(HTTPConfig{BaseURL: server.URL, Client: server.Client(), Credential: strings.Repeat("x", 32), Timeout: time.Second})
			if err != nil {
				t.Fatal(err)
			}
			authority := &IngressAuthority{Client: client, NodeID: "edge_01", ProcessEpoch: "epoch_0001"}
			before, err := authority.Snapshot(t.Context())
			if err != nil || len(before) != 1 {
				t.Fatalf("initial authority: %v", err)
			}
			// Poll the clock the authority reads: a fixed sleep past the expiry can wake a tick early on
			// Windows' ~15.6 ms wall clock, leaving "now" equal to the expiry, which is not yet expired.
			for !time.Now().After(before[0].ExpiresAt) {
				time.Sleep(time.Millisecond)
			}
			after, err := authority.Snapshot(t.Context())
			if calls.Load() != 2 {
				t.Fatal("expired authority reused inside the refresh interval")
			}
			switch outcome {
			case "renewed":
				if err != nil || len(after) != 1 || !after[0].ExpiresAt.After(before[0].ExpiresAt) || after[0].Validate(time.Now().UTC()) != nil {
					t.Fatalf("renewed authority missing: %v", err)
				}
			case "withdrawn":
				if err != nil || len(after) != 0 {
					t.Fatalf("withdrawn authority retained: %v", err)
				}
			case "unavailable":
				// F21-17: while control is unreachable a public decision is renewed locally.
				if err != nil || len(after) != 1 || after[0].Validate(time.Now().UTC()) != nil {
					t.Fatalf("outage dropped public authority: %d %v", len(after), err)
				}
				if _, out := authority.OutOfSync(); !out {
					t.Fatal("outage not reported out of sync")
				}
			}
		})
	}
}

// F21-17: during a control-plane outage the edge keeps serving its last good public decisions and
// stops asking on every request; restricted decisions lapse at their expiry; the first good refresh
// after the outage replaces the set (a decision withdrawn meanwhile is gone).
func TestIngressAuthorityKeepsPublicDecisionsThroughAControlOutage(t *testing.T) {
	var calls atomic.Int32
	var down atomic.Bool
	public := ingressAuthorityTestDecision(time.Now().UTC())
	restricted := public
	restricted.DecisionID, restricted.Binding.Hostname, restricted.Binding.Audience = "decision_02", "team.customer.test", "team"
	restricted.PrincipalID, restricted.GrantID, restricted.GrantGeneration, restricted.MembershipGeneration = "principal_01", "grant_01", 1, 1
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if down.Load() {
			w.WriteHeader(503)
			return
		}
		now := time.Now().UTC()
		p, q := public, restricted
		p.IssuedAt, p.ExpiresAt = now, now.Add(150*time.Millisecond)
		q.IssuedAt, q.ExpiresAt = now, now.Add(150*time.Millisecond)
		decisions := []connectorprotocol.IngressDecision{p, q}
		if calls.Load() > 3 { // after the outage the restricted route was withdrawn
			decisions = decisions[:1]
		}
		json.NewEncoder(w).Encode(map[string]any{"complete": true, "decisions": decisions})
	}))
	defer server.Close()
	client, err := NewHTTPClient(HTTPConfig{BaseURL: server.URL, Client: server.Client(), Credential: strings.Repeat("x", 32), Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	authority := &IngressAuthority{Client: client, NodeID: public.EdgeNodeID, ProcessEpoch: public.EdgeProcessEpoch}
	if got, err := authority.Snapshot(t.Context()); err != nil || len(got) != 2 {
		t.Fatalf("initial snapshot: %d %v", len(got), err)
	}
	down.Store(true)
	time.Sleep(200 * time.Millisecond) // both decisions expired
	got, err := authority.Snapshot(t.Context())
	if err != nil || len(got) != 1 || got[0].Binding.Audience != "public" || got[0].Validate(time.Now().UTC()) != nil {
		t.Fatalf("outage: %d decisions %v, want the public one renewed", len(got), err)
	}
	if _, out := authority.OutOfSync(); !out {
		t.Fatal("outage not reported out of sync")
	}
	during := calls.Load()
	for i := 0; i < 50; i++ {
		if _, err := authority.Snapshot(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if extra := calls.Load() - during; extra > 1 {
		t.Fatalf("%d fetches during backoff, want at most one", extra)
	}
	down.Store(false)
	calls.Store(3)
	authority.mu.Lock()
	authority.retryAt = time.Time{}
	authority.mu.Unlock()
	authority.Invalidate()
	got, err = authority.Snapshot(t.Context())
	if err != nil || len(got) != 1 || got[0].Binding.Audience != "public" {
		t.Fatalf("after the outage: %d %v", len(got), err)
	}
	if _, out := authority.OutOfSync(); out {
		t.Fatal("still out of sync after a good refresh")
	}
}

// ingressStallProofNow is a decision issue time that a stalled run cannot outlive. A decision lives at most
// IngressAuthorityLifetime (10 s) and the client reads the real clock, so under a loaded -race run a test whose server
// stamps the current time can have its decisions expire before they are read. A minute ahead is inside MaxClockSkew.
func ingressStallProofNow() time.Time {
	return time.Now().UTC().Add(connectorprotocol.MaxClockSkew / 2)
}

// F21-38: an edge that holds the current version gets fresh times only. An idle edge with 200
// decisions pulling every refresh interval for a minute moves a small fraction of the full bytes,
// and a changed set is fetched whole.
func TestIngressAuthorityAsksForAVersionAndIdleBytesStaySmall(t *testing.T) {
	base := ingressAuthorityTestDecision(time.Now().UTC())
	var bytesSent, fullBytes atomic.Int64
	var fulls, unchanged atomic.Int32
	changed := atomic.Bool{}
	var stamped atomic.Int64 // the issue time of the server's latest answer
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Version string `json:"version"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		now := ingressStallProofNow()
		stamped.Store(now.UnixNano())
		decisions := make([]connectorprotocol.IngressDecision, 200)
		for i := range decisions {
			d := base
			d.DecisionID, d.Binding.Hostname, d.Binding.RouteID = "decision_"+strings.Repeat("x", 8)+string(rune('a'+i%26))+string(rune('a'+i/26)), "h"+string(rune('a'+i%26))+string(rune('a'+i/26))+".customer.test", "route_"+string(rune('a'+i%26))+string(rune('a'+i/26))
			d.IssuedAt, d.ExpiresAt = now, now.Add(8*time.Second+time.Duration(i)*time.Millisecond)
			decisions[i] = d
		}
		if changed.Load() {
			decisions = decisions[:199]
		}
		version := connectorprotocol.IngressVersion(decisions, nil, nil, nil, nil, nil, nil, nil)
		body := map[string]any{"complete": true, "version": version, "decisions": decisions}
		if in.Version == version {
			expires := make([]time.Time, len(decisions))
			for i, d := range decisions {
				expires[i] = d.ExpiresAt
			}
			body = map[string]any{"complete": true, "unchanged": true, "version": version, "issued_at": now, "expires_at": expires}
			unchanged.Add(1)
		} else {
			fulls.Add(1)
		}
		encoded, _ := json.Marshal(body)
		bytesSent.Add(int64(len(encoded)))
		if in.Version != version {
			fullBytes.Store(int64(len(encoded)))
		}
		w.Write(encoded)
	}))
	defer server.Close()
	client, err := NewHTTPClient(HTTPConfig{BaseURL: server.URL, Client: server.Client(), Credential: strings.Repeat("x", 32), Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	authority := &IngressAuthority{Client: client, NodeID: base.EdgeNodeID, ProcessEpoch: base.EdgeProcessEpoch}
	for i := 0; i < 12; i++ { // a minute of refresh intervals
		if got, err := authority.snapshot(t.Context(), true); err != nil || len(got) != 200 {
			t.Fatalf("pull %d: %d %v", i, len(got), err)
		}
	}
	if fulls.Load() != 1 || unchanged.Load() != 11 {
		t.Fatalf("%d full and %d unchanged answers, want 1 and 11", fulls.Load(), unchanged.Load())
	}
	if perMinute, budget := bytesSent.Load(), fullBytes.Load()*3; perMinute > budget {
		t.Fatalf("idle edge moved %d bytes in a minute, budget %d", perMinute, budget)
	}
	got, err := authority.snapshot(t.Context(), true)
	if err != nil || len(got) != 200 {
		t.Fatalf("last idle pull: %d %v", len(got), err)
	}
	if lifetime := got[0].ExpiresAt.Sub(got[0].IssuedAt); got[0].IssuedAt.UnixNano() != stamped.Load() || lifetime < 8*time.Second {
		t.Fatalf("unchanged answer did not refresh the decision times: issued %s, lifetime %s", got[0].IssuedAt, lifetime)
	}
	changed.Store(true)
	if got, err := authority.snapshot(t.Context(), true); err != nil || len(got) != 199 || fulls.Load() != 2 {
		t.Fatalf("changed set: %d decisions, %d full answers, %v", len(got), fulls.Load(), err)
	}
}

// F21-17: with the background loop running, an accept never waits on the control plane. While it
// hangs, the last decisions are served past their expiry (public renewed locally, restricted
// lapsed), and only a newer snapshot revokes one.
func TestIngressAuthorityAcceptNeverWaitsOnAHangingControlPlane(t *testing.T) {
	var hang, withdrawn atomic.Bool
	release := make(chan struct{})
	public := ingressAuthorityTestDecision(time.Now().UTC())
	restricted := public
	restricted.DecisionID, restricted.Binding.Hostname, restricted.Binding.Audience = "decision_02", "team.customer.test", "team"
	restricted.PrincipalID, restricted.GrantID, restricted.GrantGeneration, restricted.MembershipGeneration = "principal_01", "grant_01", 1, 1
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hang.Load() {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		now := time.Now().UTC()
		p, q := public, restricted
		p.IssuedAt, p.ExpiresAt = now, now.Add(300*time.Millisecond)
		q.IssuedAt, q.ExpiresAt = now, now.Add(300*time.Millisecond)
		decisions := []connectorprotocol.IngressDecision{p, q}
		if withdrawn.Load() {
			decisions = nil
		}
		json.NewEncoder(w).Encode(map[string]any{"complete": true, "decisions": decisions})
	}))
	defer server.Close()
	defer close(release)
	client, err := NewHTTPClient(HTTPConfig{BaseURL: server.URL, Client: server.Client(), Credential: strings.Repeat("x", 32), Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	authority := &IngressAuthority{Client: client, NodeID: public.EdgeNodeID, ProcessEpoch: public.EdgeProcessEpoch}
	if err := authority.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer authority.Shutdown(context.Background())
	until := time.Now().Add(3 * time.Second)
	for {
		if got, err := authority.Snapshot(t.Context()); err == nil && len(got) == 2 {
			break
		}
		if time.Now().After(until) {
			t.Fatal("background loop never fetched")
		}
		time.Sleep(10 * time.Millisecond)
	}
	hang.Store(true)
	time.Sleep(400 * time.Millisecond) // both decisions are past their expiry
	for i := 0; i < 20; i++ {
		started := time.Now()
		got, err := authority.Snapshot(t.Context())
		if took := time.Since(started); took > 100*time.Millisecond {
			t.Fatalf("accept waited %s on the control plane", took)
		}
		if err != nil || len(got) != 1 || got[0].Binding.Audience != "public" || got[0].Validate(time.Now().UTC()) != nil {
			t.Fatalf("expired set: %d decisions, %v; want the public one served", len(got), err)
		}
	}
	// A newer snapshot is the only thing that revokes it.
	hang.Store(false)
	withdrawn.Store(true)
	until = time.Now().Add(8 * time.Second)
	for {
		got, _ := authority.Snapshot(t.Context())
		if len(got) == 0 {
			break
		}
		if time.Now().After(until) {
			t.Fatal("withdrawn decision still served after the control plane recovered")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Reads of the held snapshot do not queue behind each other or behind a scan: TunnelOffline takes the read lock only.
func TestTunnelOfflineDoesNotTakeTheWriteLock(t *testing.T) {
	a := &IngressAuthority{}
	a.mu.RLock()
	defer a.mu.RUnlock()
	done := make(chan struct{})
	go func() { a.TunnelOffline("any.tunnels.example.test"); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("TunnelOffline blocked while another reader held the lock")
	}
}

// The first answers of a freshly started server take about 2 s (the 2026-11-12 server swap: 1.7-2.0 s against
// the edge's 2 s deadline). A slow answer must still be taken, not counted as a control failure: the fetch has
// its own timeout, longer than the control timeout.
func TestIngressAuthorityTakesAnAnswerSlowerThanTheControlTimeout(t *testing.T) {
	decision := ingressAuthorityTestDecision(time.Now().UTC())
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(1500 * time.Millisecond)
		json.NewEncoder(w).Encode(map[string]any{"complete": true, "decisions": []connectorprotocol.IngressDecision{decision}})
	}))
	defer server.Close()
	client, err := NewHTTPClient(HTTPConfig{BaseURL: server.URL, Client: server.Client(), Credential: strings.Repeat("x", 32), Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	authority := &IngressAuthority{Client: client, NodeID: decision.EdgeNodeID, ProcessEpoch: decision.EdgeProcessEpoch}
	decisions, err := authority.Snapshot(context.Background())
	if err != nil || len(decisions) != 1 {
		t.Fatalf("a 1.5 s answer to a 1 s control timeout was refused: %d decisions, %v", len(decisions), err)
	}
}

// Warm closes with the first successful fetch only, never with a failed one: a replacement edge process
// must not take traffic before it knows its routes, or it denies a route it has not loaded.
func TestIngressAuthorityIsWarmOnlyAfterTheFirstSuccessfulFetch(t *testing.T) {
	decision := ingressAuthorityTestDecision(time.Now().UTC())
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			http.Error(w, "control down", http.StatusServiceUnavailable)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"complete": true, "decisions": []connectorprotocol.IngressDecision{decision}})
	}))
	defer server.Close()
	client, err := NewHTTPClient(HTTPConfig{BaseURL: server.URL, Client: server.Client(), Credential: strings.Repeat("x", 32), Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	authority := &IngressAuthority{Client: client, NodeID: decision.EdgeNodeID, ProcessEpoch: decision.EdgeProcessEpoch}
	if _, err := authority.Snapshot(context.Background()); err == nil {
		t.Fatal("the failing first fetch succeeded")
	}
	select {
	case <-authority.Warm():
		t.Fatal("warm after a failed fetch")
	default:
	}
	authority.retryAt = time.Time{}
	if _, err := authority.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-authority.Warm():
	default:
		t.Fatal("not warm after the first successful fetch")
	}
}

// A caller with a short deadline that starts the shared fetch gives up alone: the fetch keeps its own bound,
// so a slow answer lands and no control failure is counted (server deploys 2026-11-12: a 2 s public TCP
// reconcile cancelled 2-3 s desired-state answers, 499 on the server, a control failure on the edge).
func TestIngressAuthoritySharedFetchOutlivesTheCallerThatStartedIt(t *testing.T) {
	decision := ingressAuthorityTestDecision(time.Now().UTC())
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		time.Sleep(600 * time.Millisecond)
		json.NewEncoder(w).Encode(map[string]any{"complete": true, "decisions": []connectorprotocol.IngressDecision{decision}})
	}))
	defer server.Close()
	client, err := NewHTTPClient(HTTPConfig{BaseURL: server.URL, Client: server.Client(), Credential: strings.Repeat("x", 32), Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	authority := &IngressAuthority{Client: client, NodeID: decision.EdgeNodeID, ProcessEpoch: decision.EdgeProcessEpoch}
	short, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := authority.Snapshot(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("short caller: %v, want its own deadline", err)
	}
	decisions, err := authority.Snapshot(context.Background())
	if err != nil || len(decisions) != 1 || calls.Load() != 1 {
		t.Fatalf("after the short caller: %d decisions, %v, %d fetches; want the one shared answer", len(decisions), err, calls.Load())
	}
	if _, out := authority.OutOfSync(); out || authority.failures != 0 {
		t.Fatalf("a caller's deadline counted as a control failure (failures=%d)", authority.failures)
	}
}

// A caller fenced by Invalidate whose deadline passes during a slow refresh gets the held decisions, not an error:
// a TLS handshake that got the error was dropped (edge handover 2026-11-12 22:28Z: a temporary tunnel closed after 2 s).
func TestIngressAuthorityFencedCallerGetsTheHeldSetWhenTheRefreshIsSlow(t *testing.T) {
	decision := ingressAuthorityTestDecision(time.Now().UTC())
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) > 1 {
			time.Sleep(600 * time.Millisecond)
		}
		json.NewEncoder(w).Encode(map[string]any{"complete": true, "decisions": []connectorprotocol.IngressDecision{decision}})
	}))
	defer server.Close()
	client, err := NewHTTPClient(HTTPConfig{BaseURL: server.URL, Client: server.Client(), Credential: strings.Repeat("x", 32), Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	authority := &IngressAuthority{Client: client, NodeID: decision.EdgeNodeID, ProcessEpoch: decision.EdgeProcessEpoch}
	if got, err := authority.Snapshot(context.Background()); err != nil || len(got) != 1 {
		t.Fatalf("first fetch: %d decisions, %v", len(got), err)
	}
	authority.Invalidate()
	short, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	got, err := authority.Snapshot(short)
	if err != nil || len(got) != 1 {
		t.Fatalf("fenced caller during a slow refresh: %d decisions, %v; want the held one", len(got), err)
	}
}

// A route update publishes the new decision before the edge activates the new rule: the active rule (older route
// generation) is served on it, but nothing else may differ and a rule newer than the decision is refused.
func TestIngressAuthorityServesAnOlderRuleOnTheNewerDecisionOfTheSameRoute(t *testing.T) {
	now := time.Now().UTC()
	decision := ingressAuthorityTestDecision(now)
	decision.Binding.RouteGeneration = 5
	authority := &IngressAuthority{Client: &HTTPClient{}, NodeID: decision.EdgeNodeID, ProcessEpoch: decision.EdgeProcessEpoch, fetched: now, decisions: []connectorprotocol.IngressDecision{decision}}
	rule := route.RouteRule{RouteID: decision.Binding.RouteID, TunnelID: decision.Binding.TunnelID, AccountID: decision.Binding.AccountID, ConnectorID: decision.ConnectorID, ConnectorSessionID: decision.SessionID, ConnectorProcessGeneration: decision.ProcessGeneration, ConfigGeneration: decision.ConfigGeneration, AssignmentGeneration: decision.AssignmentGeneration, RouteGeneration: 4, AccessMode: decision.Binding.Audience, ViewerPolicyGeneration: decision.PolicyGeneration, Hostname: decision.Binding.Hostname}
	if got, err := authority.Resolve(context.Background(), rule); err != nil || got.Binding.RouteGeneration != 5 {
		t.Fatalf("older rule on the newer decision: generation=%d err=%v", got.Binding.RouteGeneration, err)
	}
	for name, mutate := range map[string]func(*route.RouteRule){
		"rule newer than the decision": func(r *route.RouteRule) { r.RouteGeneration = 6 },
		"audience changed":             func(r *route.RouteRule) { r.AccessMode = "private" },
		"policy generation changed":    func(r *route.RouteRule) { r.ViewerPolicyGeneration++ },
		"another carrier session":      func(r *route.RouteRule) { r.ConnectorSessionID = "session_other" },
	} {
		denied := rule
		mutate(&denied)
		if _, err := authority.Resolve(context.Background(), denied); !errors.Is(err, connectorprotocol.ErrIngressDenied) {
			t.Fatalf("%s: %v, want denied", name, err)
		}
	}
}

// A request asks for its own hostname's decisions, with the same local renewal servedLocked gives the whole set.
func TestSnapshotForHostServesTheSameDecisionsAsTheWholeSet(t *testing.T) {
	now := time.Now().UTC()
	var decisions []connectorprotocol.IngressDecision
	for i := 0; i < 50; i++ {
		var d connectorprotocol.IngressDecision
		d.Binding.Hostname = fmt.Sprintf("r%d.tunnels.example.test", i%10)
		d.Binding.PublicationID = fmt.Sprintf("endpoint_%d", i)
		d.Binding.Audience = []string{"public", "team"}[i%2]
		d.IssuedAt, d.ExpiresAt = now.Add(-time.Second), now.Add([]time.Duration{-time.Minute, time.Hour, time.Second}[i%3])
		decisions = append(decisions, d)
	}
	a := &IngressAuthority{stop: func() {}, fetched: now, decisions: decisions}
	a.mu.Lock()
	a.indexDecisionsLocked()
	a.mu.Unlock()
	for host := range a.byHost {
		whole, err := a.snapshot(context.Background(), false)
		if err != nil {
			t.Fatal(err)
		}
		var want []connectorprotocol.IngressDecision
		for _, d := range whole {
			if d.Binding.Hostname == host {
				want = append(want, d)
			}
		}
		got, err := a.snapshotFor(context.Background(), false, host)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) || len(got) == 0 && host != "" && len(a.byHost[host]) == 0 {
			t.Fatalf("host %s: %d decisions, the whole set has %d", host, len(got), len(want))
		}
		for i := range got {
			if got[i].Binding.PublicationID != want[i].Binding.PublicationID {
				t.Fatalf("host %s decision %d: %s, want %s", host, i, got[i].Binding.PublicationID, want[i].Binding.PublicationID)
			}
		}
	}
}

// Through a control outage (an error, or no answer at all) a refresh that is backing off never wakes the background
// loop: the loop refreshes too, so it woke itself without pause and used a whole core. When the server answers again, a
// route added and one withdrawn meanwhile arrive when the backoff ends, with no request asking for them.
func TestIngressAuthorityLoopSleepsThroughAControlOutage(t *testing.T) {
	for _, kind := range []string{"error", "timeout"} {
		t.Run(kind, func(t *testing.T) {
			var down atomic.Bool
			var hostname atomic.Value
			hostname.Store("before.customer.test")
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if down.Load() && kind == "timeout" {
					<-r.Context().Done()
					return
				}
				if down.Load() {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				decision := ingressAuthorityTestDecision(time.Now().UTC())
				decision.Binding.Hostname = hostname.Load().(string)
				_ = json.NewEncoder(w).Encode(map[string]any{"complete": true, "decisions": []connectorprotocol.IngressDecision{decision}})
			}))
			defer server.Close()
			client, err := NewHTTPClient(HTTPConfig{BaseURL: server.URL, Client: server.Client(), Credential: strings.Repeat("x", 32), Timeout: time.Second})
			if err != nil {
				t.Fatal(err)
			}
			client.ingress.Timeout = 200 * time.Millisecond
			decision := ingressAuthorityTestDecision(time.Now().UTC())
			authority := &IngressAuthority{Client: client, NodeID: decision.EdgeNodeID, ProcessEpoch: decision.EdgeProcessEpoch, wake: make(chan struct{}, 1)}
			if _, err := authority.refresh(t.Context(), false); err != nil {
				t.Fatal(err)
			}
			down.Store(true)
			_, _ = authority.refresh(t.Context(), true)
			if _, out := authority.OutOfSync(); !out {
				t.Fatal("the refresh did not fail")
			}
			authority.mu.Lock()
			authority.fetched = time.Now().Add(-time.Minute) // the outage has lasted a minute
			authority.retryAt = time.Now().Add(1300 * time.Millisecond)
			retryAt := authority.retryAt
			authority.mu.Unlock()
			_, _ = authority.refresh(t.Context(), true)
			select {
			case <-authority.wake:
				t.Fatal("a refresh that is backing off woke the loop")
			default:
			}

			hostname.Store("after.customer.test")
			down.Store(false)
			if err := authority.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			defer authority.Shutdown(context.Background())
			for {
				authority.mu.Lock()
				_, added := authority.byHost["after.customer.test"]
				_, kept := authority.byHost["before.customer.test"]
				authority.mu.Unlock()
				if added && !kept {
					break
				}
				if time.Since(retryAt) > 500*time.Millisecond { // the 1 s tick after 1.3 s comes 0.7 s late
					t.Fatalf("%v after the backoff: new route present=%t, withdrawn route present=%t", time.Since(retryAt), added, kept)
				}
				time.Sleep(5 * time.Millisecond)
			}
		})
	}
}
