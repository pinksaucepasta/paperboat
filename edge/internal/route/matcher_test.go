package route

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// newTestGenerationRegistry builds a registry through the live options constructor
// (the plain NewGenerationRegistry wrapper was deleted as dead).
func newTestGenerationRegistry(tb testing.TB) *GenerationRegistry {
	tb.Helper()
	registry, err := NewGenerationRegistryWithOptions(GenerationRegistryOptions{})
	if err != nil {
		tb.Fatal(err)
	}
	return registry
}

func matcherRule(id, host, matchType, pathPrefix string, priority int) RouteRule {
	rule := RouteRule{ID: id, Kind: HelperHTTPSWSS, MatchType: matchType, Hostname: host, PathPrefix: pathPrefix, Priority: priority, Target: "127.0.0.1:8080", OriginScheme: "http", ObservedState: "ready"}
	if matchType == MatchOneLabelWildcard {
		rule.Hostname = ""
		rule.WildcardSuffix = host
	}
	return rule
}

func activateMatcher(t *testing.T, registry *GenerationRegistry, generation uint64, rules []RouteRule) {
	t.Helper()
	if err := registry.StageGeneration(generation, rules); err != nil {
		t.Fatal(err)
	}
	if err := registry.MarkGenerationReady(generation); err != nil {
		t.Fatal(err)
	}
	if err := registry.ActivateGeneration(context.Background(), generation, time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestGenerationRegistryPrecedenceAndPathBoundaries(t *testing.T) {
	registry := newTestGenerationRegistry(t)
	activateMatcher(t, registry, 1, []RouteRule{
		matcherRule("catch", "", MatchCatchAll, "/", 1000),
		matcherRule("wild", "example.test", MatchOneLabelWildcard, "/", 100),
		matcherRule("nested-wild", "foo.example.test", MatchOneLabelWildcard, "/", 100),
		matcherRule("exact", "app.example.test", MatchExact, "/", 100),
		matcherRule("api", "app.example.test", MatchExact, "/api", 100),
		matcherRule("api-v1", "app.example.test", MatchExact, "/api/v1", 100),
	})
	tests := []struct {
		host, path, id string
	}{
		{"app.example.test", "/", "exact"},
		{"app.example.test", "/api", "api"},
		{"app.example.test", "/api/v1/users", "api-v1"},
		{"app.example.test", "/apix", "exact"},
		{"other.example.test", "/any", "wild"},
		{"a.b.foo.example.test", "/any", "catch"},
	}
	for _, test := range tests {
		match, err := registry.Match(test.host, test.path)
		if err != nil || match.Rule.ID != test.id {
			t.Fatalf("match %s%s = %s/%v, want %s", test.host, test.path, match.Rule.ID, err, test.id)
		}
	}
	if _, err := registry.Match("other.foo.example.test", "/"); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Match("other.foo.example.test", "/bad//path"); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("invalid path error = %v", err)
	}
}

func TestGenerationRegistryRefusesATieOnlyWhereItIsAndAnInvalidWildcard(t *testing.T) {
	registry := newTestGenerationRegistry(t)
	off := matcherRule("off", "app.example.test", MatchExact, "/", 10)
	off.DesiredState = "disabled"
	activateMatcher(t, registry, 1, []RouteRule{
		matcherRule("first", "app.example.test", MatchExact, "/api", 10),
		matcherRule("second", "app.example.test", MatchExact, "/api", 10),
		matcherRule("below", "app.example.test", MatchExact, "/api/v1", 10),
		matcherRule("above", "app.example.test", MatchExact, "/", 10),
		off,
		matcherRule("other", "other.example.test", MatchExact, "/api", 10),
	})
	for _, test := range []struct {
		host, path, id string
		err            error
	}{
		{"app.example.test", "/api", "", ErrMatchConflict},
		{"app.example.test", "/api/v2", "", ErrMatchConflict},
		{"app.example.test", "/api/v1", "below", nil},
		{"app.example.test", "/", "above", nil},
		{"other.example.test", "/api", "other", nil},
	} {
		if match, err := registry.Match(test.host, test.path); err != test.err || match.Rule.ID != test.id {
			t.Errorf("%s%s = %q, %v; want %q, %v", test.host, test.path, match.Rule.ID, err, test.id, test.err)
		}
	}
	invalid := matcherRule("recursive", "*.example.test", MatchOneLabelWildcard, "/", 1)
	invalid.WildcardSuffix = "*.example.test"
	if err := registry.StageGeneration(2, []RouteRule{invalid}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("recursive wildcard error = %v", err)
	}
	if _, err := registry.Match("a.b.example.test", "/"); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("inactive match = %v", err)
	}
}

func TestGenerationRegistryIDNAAndTiePriority(t *testing.T) {
	registry := newTestGenerationRegistry(t)
	rule := matcherRule("unicode", "xn--bcher-kva.example.test", MatchExact, "/", 10)
	activateMatcher(t, registry, 1, []RouteRule{rule})
	match, err := registry.Match("bücher.example.test.", "/")
	if err != nil || match.Rule.ID != "unicode" {
		t.Fatalf("IDNA match = %+v, %v", match, err)
	}
	if err := registry.StageGeneration(2, []RouteRule{matcherRule("bad", "bad..example.test", MatchExact, "/", 1)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid IDNA error = %v", err)
	}
	if err := registry.StageGeneration(2, []RouteRule{
		matcherRule("low", "same.example.test", MatchExact, "/", 20),
		matcherRule("high", "same.example.test", MatchExact, "/", 10),
	}); err != nil {
		t.Fatal(err)
	}
	if err := registry.MarkGenerationReady(2); err != nil {
		t.Fatal(err)
	}
	if err := registry.ActivateGeneration(context.Background(), 2, time.Second); err != nil {
		t.Fatal(err)
	}
	match, err = registry.Match("same.example.test", "/")
	if err != nil || match.Rule.ID != "high" {
		t.Fatalf("priority match = %+v, %v", match, err)
	}
}

func TestGenerationRegistryReadyThenAtomicDrainHandoff(t *testing.T) {
	registry := newTestGenerationRegistry(t)
	activateMatcher(t, registry, 1, []RouteRule{matcherRule("old", "app.example.test", MatchExact, "/", 1)})
	oldLease, oldMatch, err := registry.Acquire(context.Background(), "app.example.test", "/")
	if err != nil || oldMatch.Rule.ID != "old" {
		t.Fatalf("old lease = %+v, %v", oldMatch, err)
	}
	if err := registry.StageGeneration(2, []RouteRule{matcherRule("new", "app.example.test", MatchExact, "/", 1)}); err != nil {
		t.Fatal(err)
	}
	if err := registry.MarkGenerationReady(2); err != nil {
		t.Fatal(err)
	}
	activated := make(chan error, 1)
	go func() { activated <- registry.ActivateGeneration(context.Background(), 2, time.Second) }()
	deadline := time.Now().Add(time.Second)
	for registry.Generation() != 2 {
		if time.Now().After(deadline) {
			t.Fatal("new generation was not atomically promoted")
		}
		time.Sleep(time.Millisecond)
	}
	newMatch, err := registry.Match("app.example.test", "/")
	if err != nil || newMatch.Rule.ID != "new" || newMatch.Generation != 2 {
		t.Fatalf("new match = %+v, %v", newMatch, err)
	}
	select {
	case err := <-activated:
		t.Fatalf("activation drained before old close: %v", err)
	default:
	}
	if err := oldLease.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-activated:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("old generation did not drain")
	}
	select {
	case <-oldLease.Done():
	default:
		t.Fatal("old lease did not close")
	}
}

func TestGenerationRegistryPolicyFenceCancelsOnlyAffectedRoute(t *testing.T) {
	registry := newTestGenerationRegistry(t)
	affected := matcherRule("affected", "private.example.test", MatchExact, "/", 1)
	affected.RouteID, affected.AccountID, affected.TunnelID = "route_affected", "account_1", "tunnel_1"
	unaffected := matcherRule("unaffected", "other.example.test", MatchExact, "/", 1)
	unaffected.RouteID, unaffected.AccountID, unaffected.TunnelID = "route_other", "account_1", "tunnel_1"
	activateMatcher(t, registry, 1, []RouteRule{affected, unaffected})
	affectedLease, _, err := registry.Acquire(context.Background(), affected.Hostname, "/stream")
	if err != nil {
		t.Fatal(err)
	}
	unaffectedLease, _, err := registry.Acquire(context.Background(), unaffected.Hostname, "/stream")
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.StageGeneration(2, []RouteRule{unaffected}); err != nil {
		t.Fatal(err)
	}
	if err := registry.MarkGenerationReady(2); err != nil {
		t.Fatal(err)
	}
	if err := registry.ActivateGenerationFencedRoutes(context.Background(), 2, []RouteIdentity{{AccountID: "account_1", TunnelID: "tunnel_1", RouteID: "route_affected"}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-affectedLease.Context().Done():
	default:
		t.Fatal("affected route lease remained active after policy fence")
	}
	select {
	case <-unaffectedLease.Context().Done():
		t.Fatal("unaffected route lease was canceled by policy fence")
	default:
	}
	if _, err := registry.Match(affected.Hostname, "/new-request"); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("affected route still admits new requests: %v", err)
	}
	if match, err := registry.Match(unaffected.Hostname, "/new-request"); err != nil || match.Rule.RouteID != unaffected.RouteID {
		t.Fatalf("unaffected route unavailable after fence: %+v, %v", match, err)
	}
	_ = affectedLease.Close()
	_ = unaffectedLease.Close()
}

func TestGenerationRegistryDrainTimeoutAndFailedReadinessPreserveActive(t *testing.T) {
	registry := newTestGenerationRegistry(t)
	activateMatcher(t, registry, 1, []RouteRule{matcherRule("old", "app.example.test", MatchExact, "/", 1)})
	if err := registry.ApplyGeneration(context.Background(), 2, []RouteRule{matcherRule("failed", "app.example.test", MatchExact, "/", 1)}, func(context.Context, []RouteRule) error {
		return errors.New("origin not ready")
	}, time.Millisecond); err == nil {
		t.Fatal("failed readiness activated")
	}
	match, err := registry.Match("app.example.test", "/")
	if err != nil || match.Rule.ID != "old" {
		t.Fatalf("failed readiness changed active = %+v, %v", match, err)
	}
	oldLease, _, err := registry.Acquire(context.Background(), "app.example.test", "/")
	if err != nil {
		t.Fatal(err)
	}
	activateErr := make(chan error, 1)
	go func() {
		activateErr <- registry.ApplyGeneration(context.Background(), 3, []RouteRule{matcherRule("next", "app.example.test", MatchExact, "/", 1)}, func(context.Context, []RouteRule) error { return nil }, 5*time.Millisecond)
	}()
	select {
	case err := <-activateErr:
		if !errors.Is(err, ErrDrainTimeout) {
			t.Fatalf("drain error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("drain timeout did not fire")
	}
	if _, err := registry.Match("app.example.test", "/"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-oldLease.Context().Done():
	case <-time.After(time.Second):
		t.Fatal("timed out old lease was not canceled")
	}
	_ = oldLease.Close()
}

func TestGenerationRegistryConcurrentAcquireRelease(t *testing.T) {
	registry := newTestGenerationRegistry(t)
	activateMatcher(t, registry, 1, []RouteRule{matcherRule("route", "app.example.test", MatchExact, "/", 1)})
	var wait sync.WaitGroup
	for i := 0; i < 32; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for j := 0; j < 50; j++ {
				lease, _, err := registry.Acquire(context.Background(), "app.example.test", "/")
				if err != nil {
					t.Errorf("acquire: %v", err)
					return
				}
				if !strings.HasPrefix(lease.Match().Rule.ID, "route") {
					t.Errorf("unexpected match: %+v", lease.Match())
				}
				_ = lease.Close()
			}
		}()
	}
	wait.Wait()
}

func TestHTTPSHostnameAuthorityIgnoresPathsButNotPublicationBounds(t *testing.T) {
	for _, test := range []struct {
		name string
		rule RouteRule
		host string
		want bool
	}{
		{"path", RouteRule{Kind: TunnelHTTPSWSS, MatchType: MatchExact, Hostname: "app.test", PathPrefix: "/api"}, "app.test", true},
		{"other host", RouteRule{Kind: TunnelHTTPSWSS, MatchType: MatchExact, Hostname: "app.test"}, "other.test", false},
		{"wildcard", RouteRule{Kind: TunnelHTTPSWSS, MatchType: MatchOneLabelWildcard, WildcardSuffix: "app.test"}, "one.app.test", true},
		{"deep wildcard", RouteRule{Kind: TunnelHTTPSWSS, MatchType: MatchOneLabelWildcard, WildcardSuffix: "app.test"}, "two.one.app.test", false},
		{"catchall does not authorize names", RouteRule{Kind: TunnelHTTPSWSS, MatchType: MatchCatchAll, Hostname: "app.test"}, "other.test", false},
		{"tls not https", RouteRule{Kind: TunnelTLS, MatchType: MatchExact, Hostname: "app.test"}, "app.test", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := httpsHostnameMatch(test.rule, test.host); got != test.want {
				t.Fatalf("hostname eligibility=%v want=%v", got, test.want)
			}
		})
	}
}

// A tunnel's catch-all route carries the tunnel's own hostname: the edge used to reject it as an
// invalid route, which failed every route reconcile on that edge and left the tunnel pending.
func TestGenerationRegistryScopesCatchAllToItsHostname(t *testing.T) {
	registry := newTestGenerationRegistry(t)
	activateMatcher(t, registry, 1, []RouteRule{
		matcherRule("default", "one.example.test", MatchManagedExact, "", 100),
		matcherRule("two", "one.example.test", MatchCatchAll, "/two", 100),
		matcherRule("other-two", "other.example.test", MatchCatchAll, "/two", 100),
	})
	for _, test := range []struct{ host, path, id string }{
		{"one.example.test", "/two/x", "two"},
		{"one.example.test", "/", "default"},
		{"other.example.test", "/two", "other-two"},
	} {
		match, err := registry.Match(test.host, test.path)
		if err != nil || match.Rule.ID != test.id {
			t.Fatalf("match %s%s = %s/%v, want %s", test.host, test.path, match.Rule.ID, err, test.id)
		}
	}
	if match, err := registry.Match("third.example.test", "/two"); err == nil {
		t.Fatalf("a host-scoped catch-all answered another tenant's name: %s", match.Rule.ID)
	}
	if err := registry.StageGeneration(2, []RouteRule{{ID: "w", Kind: TunnelHTTPSWSS, MatchType: MatchCatchAll, WildcardSuffix: "example.test", Target: "r", ObservedState: "ready"}}); err == nil {
		t.Fatal("a catch-all with a wildcard suffix was accepted")
	}
}

// A route change elsewhere on the edge must not reset a download on a route that did not change:
// the drain timeout used to cancel every stream on the old generation, so a 16 MiB tunnel download
// died whenever any other route's state changed within its lifetime.
func TestActivateGenerationKeepsStreamsOnUnchangedRoutesPastTheDrainTimeout(t *testing.T) {
	registry := newTestGenerationRegistry(t)
	kept := matcherRule("kept", "kept.example.test", MatchExact, "/", 1)
	kept.RouteID, kept.AccountID, kept.TunnelID, kept.ViewerPolicyGeneration = "kept", "account", "tunnel", 1
	removed := matcherRule("removed", "removed.example.test", MatchExact, "/", 1)
	repolicied := matcherRule("repolicied", "repolicied.example.test", MatchExact, "/", 1)
	repolicied.ViewerPolicyGeneration = 1
	activateMatcher(t, registry, 1, []RouteRule{kept, removed, repolicied})
	acquire := func(host string) *StreamLease {
		lease, _, err := registry.Acquire(context.Background(), host, "/")
		if err != nil {
			t.Fatal(err)
		}
		return lease
	}
	keptLease, removedLease, repoliciedLease := acquire("kept.example.test"), acquire("removed.example.test"), acquire("repolicied.example.test")
	next := kept
	next.ObservedState, next.ConfigGeneration, next.Revision = "ready", 9, 4 // bookkeeping only
	repolicied.ViewerPolicyGeneration = 2
	added := matcherRule("added", "added.example.test", MatchExact, "/", 1)
	err := registry.ApplyGeneration(context.Background(), 2, []RouteRule{next, repolicied, added}, func(context.Context, []RouteRule) error { return nil }, 10*time.Millisecond)
	if !errors.Is(err, ErrDrainTimeout) {
		t.Fatalf("drain error = %v, want a timeout that cancelled the removed and re-policied streams", err)
	}
	for name, lease := range map[string]*StreamLease{"removed": removedLease, "re-policied": repoliciedLease} {
		select {
		case <-lease.Context().Done():
		case <-time.After(time.Second):
			t.Fatalf("the stream on the %s route survived the drain", name)
		}
	}
	select {
	case <-keptLease.Context().Done():
		t.Fatal("the stream on an unchanged route was cancelled by an unrelated route change")
	case <-time.After(50 * time.Millisecond):
	}
	_ = keptLease.Close()
}
