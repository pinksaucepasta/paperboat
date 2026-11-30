package favorites

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
)

// The check site compares against Max(), which reads limits.Limits.Favorites.
func TestMaxFollowsCentralLimit(t *testing.T) {
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.Favorites = 2 })
	if Max() != 2 {
		t.Fatalf("Max() = %d, want 2", Max())
	}
}
