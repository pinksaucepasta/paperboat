package tunnelv1

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
)

func TestLeaseDomainsFollowCentralLimit(t *testing.T) {
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.DomainsPerTemporaryTunnel = 1 })
	if _, err := NormalizeLeaseDomains([]string{"a.example.com", "b.example.com"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("2 domains with a limit of 1: %v, want ErrInvalidInput", err)
	}
}
