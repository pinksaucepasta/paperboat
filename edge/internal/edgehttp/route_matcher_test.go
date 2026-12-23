package edgehttp

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/edge/internal/route"
)

type fixedMatcher struct {
	rule  route.RouteRule
	lease *route.StreamLease
}

func (m *fixedMatcher) Match(string, string) (route.RouteMatch, error) {
	return route.RouteMatch{Rule: m.rule}, nil
}

func (m *fixedMatcher) Acquire(ctx context.Context, _, _ string) (*route.StreamLease, route.RouteMatch, error) {
	match := route.RouteMatch{Rule: m.rule}
	m.lease = route.NewStreamLease(ctx, match)
	return m.lease, match, nil
}

// While a temporary tunnel made permanent and its tunnel both hold the name, a request goes to the tunnel, whichever matcher
// answers first; any other overlap is still refused.
func TestCompositeRouteMatcherPrefersTheTunnelALeaseBecame(t *testing.T) {
	leased := route.RouteRule{ID: "tunnel", ResourceKind: "tunnel", Kind: route.TunnelHTTPSWSS, Leased: true, AccountID: "account", HostID: "host"}
	tunnel := route.RouteRule{ID: "tunnel", Kind: route.TunnelHTTPSWSS, AccountID: "account", HostID: "host"}
	otherAccount, otherHost, otherTunnel := tunnel, tunnel, tunnel
	otherAccount.AccountID, otherHost.HostID, otherTunnel.ID = "other", "other", "second"
	for name, test := range map[string]struct {
		rules    []route.RouteRule
		conflict bool
	}{
		"tunnel first":             {rules: []route.RouteRule{tunnel, leased}},
		"temporary tunnel first":   {rules: []route.RouteRule{leased, tunnel}},
		"another account":          {rules: []route.RouteRule{otherAccount, leased}, conflict: true},
		"another machine":          {rules: []route.RouteRule{leased, otherHost}, conflict: true},
		"two tunnels":              {rules: []route.RouteRule{tunnel, otherTunnel}, conflict: true},
		"two and temporary tunnel": {rules: []route.RouteRule{tunnel, leased, otherTunnel}, conflict: true},
		"two temporary tunnels":    {rules: []route.RouteRule{leased, leased}, conflict: true},
	} {
		t.Run(name, func(t *testing.T) {
			var owners []*fixedMatcher
			var matchers []RouteMatcher
			for _, rule := range test.rules {
				owner := &fixedMatcher{rule: rule}
				owners, matchers = append(owners, owner), append(matchers, owner)
			}
			matcher := NewCompositeRouteMatcher(matchers...)
			matched, matchErr := matcher.Match("app.example.test", "/")
			lease, acquired, err := matcher.Acquire(context.Background(), "app.example.test", "/")
			if test.conflict {
				if !errors.Is(matchErr, route.ErrMatchConflict) || !errors.Is(err, route.ErrMatchConflict) || lease != nil {
					t.Fatalf("match = %v, acquire = %v, want a conflict", matchErr, err)
				}
			} else {
				if matchErr != nil || err != nil || matched.Rule.ID != "tunnel" || acquired.Rule.ID != "tunnel" {
					t.Fatalf("match = %s %v, acquire = %s %v, want the tunnel", matched.Rule.ID, matchErr, acquired.Rule.ID, err)
				}
			}
			for _, owner := range owners {
				if owner.lease == lease {
					continue
				}
				select {
				case <-owner.lease.Done():
				default:
					t.Errorf("the unused lease of %s is still open", owner.rule.ID)
				}
			}
			if lease != nil {
				select {
				case <-lease.Done():
					t.Error("the returned lease is closed")
				default:
				}
			}
		})
	}
}
