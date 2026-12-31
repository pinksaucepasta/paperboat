package tunnelcert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/nodeauth"
)

const edge01Bearer = "edge-01-runtime-credential-0123456789012345678901"

// testNodeBearers binds each runtime bearer to exactly one node, like the self-host credential store.
type testNodeBearers map[string]string

func (b testNodeBearers) RuntimeNode(_ context.Context, bearer string) (string, error) {
	if node, ok := b[bearer]; ok {
		return node, nil
	}
	return "", nodeauth.ErrNotFound
}
func (testNodeBearers) RuntimeCredential(context.Context, string) (string, error) {
	return "", nodeauth.ErrNotFound
}
func (testNodeBearers) IsSelfHosted(context.Context, string) (bool, error) { return false, nil }

// A node's queue is reachable only with that node's own runtime credential: the shared
// edge-control credential is refused, and a node header naming another node is ignored.
func TestDistributionQueueIsScopedToTheCallersOwnCredential(t *testing.T) {
	const shared = "distribution-credential-012345678901234567890123456789"
	const edge02Bearer = "edge-02-runtime-credential-0123456789012345678901"
	now := time.Date(2026, time.August, 31, 12, 0, 0, 0, time.UTC)
	hub, err := NewDistributionHub(DistributionHubConfig{Store: newMemoryDistributionActionStore(), Keys: testSecretSource{value: bytes.Repeat([]byte{7}, 32)}, KeyReference: "distribution-test",
		NodeCredentials: testNodeBearers{edge01Bearer: "edge_01", edge02Bearer: "edge_02"},
		Credential:      []byte(shared), Now: func() time.Time { return now },
		// The identity proof is trusted here so only the credential binding decides.
		Identity: DistributionNodeIdentityResolverFunc(func(_ context.Context, r *http.Request) (DistributionNodeIdentity, error) {
			return DistributionNodeIdentity{NodeID: r.Header.Get("X-Paperboat-Edge-Node-ID"), ProcessEpoch: "epoch_0002"}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	request := DistributionRequest{Certificate: StoredCertificate{
		ID: "certificate_02", AccountID: "account_02", TunnelID: "tunnel_02", DomainID: "domain_02", Hostname: "b.example.test",
		DomainGeneration: 1, CertificateGeneration: 1, Fingerprint: [32]byte{2}, Issuer: "test", NotBefore: now.Add(-time.Minute), ExpiresAt: now.Add(24 * time.Hour),
	}, Target: DistributionTarget{NodeID: "edge_02", ProcessEpoch: "epoch_0002", Generation: 1}}
	if _, err := hub.enqueue(context.Background(), "stage", request); err != nil {
		t.Fatal(err)
	}
	pull := func(bearer, headerNode string) int {
		body, _ := json.Marshal(distributionPull{EdgeNodeID: "edge_02", EdgeProcessEpoch: "epoch_0002", Limit: 1})
		r := httptest.NewRequest(http.MethodPost, CertificateDistributionPullPath, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+bearer)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Paperboat-Edge-Node-ID", headerNode)
		w := httptest.NewRecorder()
		hub.Handler().ServeHTTP(w, r)
		return w.Code
	}
	if code := pull(shared, "edge_02"); code != http.StatusUnauthorized {
		t.Fatalf("shared credential pull = %d, want 401", code)
	}
	if code := pull(edge01Bearer, "edge_02"); code != http.StatusUnauthorized {
		t.Fatalf("node A credential with node B header pull = %d, want 401", code)
	}
	if code := pull("unknown-runtime-credential-01234567890123456789", "edge_02"); code != http.StatusUnauthorized {
		t.Fatalf("unknown credential pull = %d, want 401", code)
	}
	if code := pull(edge02Bearer, "edge_02"); code != http.StatusOK {
		t.Fatalf("node B own pull = %d, want 200", code)
	}
}

// A request deadline shorter than the issuance (the router's 15 s against a DNS-01 order) must end in "not yet"
// while the issuance carries on, so the edge's next request gets the leaf: prod falkenstein-1 got 503 every time.
func TestOnDemandIssuanceOutlivesTheRequestThatStartedIt(t *testing.T) {
	var calls atomic.Int32
	issued := make(chan error, 1)
	hub := &DistributionHub{onDemand: func(ctx context.Context, _ DistributionNodeIdentity, _ string) error {
		if calls.Add(1) > 1 {
			return nil // the leaf is active now
		}
		select {
		case <-time.After(600 * time.Millisecond):
			issued <- nil
			return nil
		case <-ctx.Done():
			issued <- ctx.Err()
			return ctx.Err()
		}
	}}
	identity := DistributionNodeIdentity{NodeID: "edge_01", ProcessEpoch: "epoch_0001"}
	await := func() error {
		parent, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		return hub.awaitOnDemand(parent, identity, "leaf.example.test")
	}
	if err := await(); !errors.Is(err, ErrCertificateNotReady) {
		t.Fatalf("first request = %v, want not-ready before its deadline", err)
	}
	if err := await(); !errors.Is(err, ErrCertificateNotReady) || calls.Load() != 1 {
		t.Fatalf("second request = %v after %d issuances, want it to wait on the one in flight", err, calls.Load())
	}
	if err := <-issued; err != nil {
		t.Fatalf("issuance was cancelled with its request: %v", err)
	}
	if err := await(); err != nil {
		t.Fatalf("request after the issuance = %v, want the leaf", err)
	}
}

// expiredParent reports a deadline ahead but is already expired, as a parent is when our wait's timer fires
// late on a loaded host.
type expiredParent struct{ context.Context }

func (expiredParent) Deadline() (time.Time, bool) {
	return time.Now().Add(100 * time.Millisecond), true
}
func (expiredParent) Err() error { return context.DeadlineExceeded }

// When our wait and the request's deadline end together, the edge still gets "not yet", never issuance_failed.
func TestOnDemandWaitEndingWithTheRequestIsNotReady(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	hub := &DistributionHub{onDemand: func(context.Context, DistributionNodeIdentity, string) error {
		<-block
		return nil
	}}
	identity := DistributionNodeIdentity{NodeID: "edge_01", ProcessEpoch: "epoch_0001"}
	err := hub.awaitOnDemand(expiredParent{context.Background()}, identity, "leaf.example.test")
	if !errors.Is(err, ErrCertificateNotReady) {
		t.Fatalf("awaitOnDemand = %v, want not-ready", err)
	}
}

// An edge that leaves while we back off between polls is a closed client (499), never "not yet".
// The edge leaves only once the backoff has begun, and the backoff never ends by itself.
func TestOnDemandEdgeLeavingMidBackoffIsCanceled(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	inBackoff := make(chan struct{})
	var entered sync.Once // a second backoff (the old code's loop) must fail the assertion, not panic here
	timers := onDemandBackoffTimer
	onDemandBackoffTimer = func(time.Duration) *time.Timer {
		entered.Do(func() { close(inBackoff) })
		return time.NewTimer(time.Hour)
	}
	defer func() { onDemandBackoffTimer = timers }()
	go func() {
		<-inBackoff
		cancel()
	}()
	hub := &DistributionHub{onDemand: func(context.Context, DistributionNodeIdentity, string) error {
		return ErrIssuanceLocked
	}}
	identity := DistributionNodeIdentity{NodeID: "edge_01", ProcessEpoch: "epoch_0001"}
	if err := hub.awaitOnDemand(parent, identity, "leaf.example.test"); !errors.Is(err, context.Canceled) {
		t.Fatalf("awaitOnDemand = %v, want the edge's cancellation", err)
	}
}

// More names than run at once: the one after them waits for its turn and is issued, though nobody asks again.
func TestOnDemandIssuancesTakeTurns(t *testing.T) {
	started, release := make(chan struct{}, onDemandRunning+1), make(chan struct{})
	hub := &DistributionHub{onDemand: func(context.Context, DistributionNodeIdentity, string) error {
		started <- struct{}{}
		<-release
		return nil
	}}
	identity := DistributionNodeIdentity{NodeID: "edge_01", ProcessEpoch: "epoch_0001"}
	var flights []*onDemandFlight
	for i := range onDemandRunning + 1 {
		flights = append(flights, hub.startOnDemand(t.Context(), identity, fmt.Sprintf("leaf-%d.example.test", i)))
	}
	for range onDemandRunning {
		<-started
	}
	select {
	case <-started:
		t.Fatal("more issuances ran at once than there are places")
	default:
	}
	close(release)
	for i, flight := range flights {
		if <-flight.done; flight.err != nil {
			t.Fatalf("name %d: %v", i, flight.err)
		}
	}
}

// Names past their domain's own limit wait for the next minute without a turn, so another domain's name is issued meanwhile,
// and get their certificate then. A visitor's request in between is told "not yet".
func TestOnDemandPastTheDomainsLimitWaitsWithoutATurn(t *testing.T) {
	waiting, nextMinute := make(chan time.Duration, onDemandRunning), make(chan time.Time)
	timers := onDemandBackoffTimer
	onDemandBackoffTimer = func(d time.Duration) *time.Timer {
		waiting <- d
		return &time.Timer{C: nextMinute}
	}
	defer func() { onDemandBackoffTimer = timers }()
	var open atomic.Bool
	hub := &DistributionHub{onDemand: func(_ context.Context, _ DistributionNodeIdentity, hostname string) error {
		if hostname != "other.example.test" && !open.Load() {
			return ErrLeafBudget
		}
		return nil
	}}
	identity := DistributionNodeIdentity{NodeID: "edge_01", ProcessEpoch: "epoch_0001"}
	var flights []*onDemandFlight
	for i := range onDemandRunning {
		flights = append(flights, hub.startOnDemand(t.Context(), identity, fmt.Sprintf("leaf-%d.example.test", i)))
	}
	for range onDemandRunning {
		if d := <-waiting; d <= 0 || d > time.Minute {
			t.Fatalf("waits %v, want until the next minute", d)
		}
	}
	other := hub.startOnDemand(t.Context(), identity, "other.example.test")
	if <-other.done; other.err != nil {
		t.Fatalf("another domain's name: %v", other.err)
	}
	visitor, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := hub.awaitOnDemand(visitor, identity, "leaf-0.example.test"); !issuancePending(err) {
		t.Fatalf("a visitor meanwhile = %v, want not yet", err)
	}
	open.Store(true)
	close(nextMinute)
	for i, flight := range flights {
		if <-flight.done; flight.err != nil {
			t.Fatalf("name %d in the next minute: %v", i, flight.err)
		}
	}
	// The wait is bounded: a limit still used up at its end is "not yet".
	limit := onDemandIssueTimeout
	onDemandIssueTimeout = 0
	defer func() { onDemandIssueTimeout = limit }()
	open.Store(false)
	last := hub.startOnDemand(t.Context(), identity, "last.example.test")
	if <-last.done; !issuancePending(last.err) {
		t.Fatalf("after the longest wait = %v, want not yet", last.err)
	}
}

// Issuances outliving their requests are bounded: past the cap a request is "not yet", never a new goroutine.
func TestOnDemandFlightsAreBounded(t *testing.T) {
	hub := &DistributionHub{flights: map[string]*onDemandFlight{}}
	for i := range maxOnDemandFlights {
		hub.flights[fmt.Sprint(i)] = &onDemandFlight{done: make(chan struct{})}
	}
	flight := hub.startOnDemand(context.Background(), DistributionNodeIdentity{NodeID: "edge_01", ProcessEpoch: "epoch_0001"}, "leaf.example.test")
	<-flight.done
	if !issuancePending(flight.err) || len(hub.flights) != maxOnDemandFlights {
		t.Fatalf("over the cap: err=%v flights=%d", flight.err, len(hub.flights))
	}
}
