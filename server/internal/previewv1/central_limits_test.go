package previewv1

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
)

func TestPreviewDomainsFollowCentralLimit(t *testing.T) {
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.DomainsPerPreview = 1 })
	if _, err := normalizePreviewDomains([]string{"a.example.com", "b.example.com"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("2 domains with a limit of 1: %v, want ErrInvalidInput", err)
	}
}
