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

// Two owners of one name are refused as a conflict, never resolved by the order the matchers are asked in.
func TestCompositeRouteMatcherRefusesOverlap(t *testing.T) {
	tunnel := route.RouteRule{ID: "tunnel", Kind: route.TunnelHTTPSWSS, AccountID: "account", HostID: "host"}
	other := tunnel
	other.ID = "second"
	for name, test := range map[string]struct {
		rules    []route.RouteRule
		conflict bool
	}{
		"one owner":           {rules: []route.RouteRule{tunnel}},
		"two tunnels":         {rules: []route.RouteRule{tunnel, other}, conflict: true},
		"the same rule twice": {rules: []route.RouteRule{tunnel, tunnel}, conflict: true},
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
