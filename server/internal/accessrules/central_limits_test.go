package accessrules

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
)

func TestEntriesFollowCentralLimit(t *testing.T) {
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.IPRuleEntries = 2 })
	if _, err := Normalize(Rules{Allow: []string{"10.0.0.1", "10.0.0.2"}}); err != nil {
		t.Fatalf("2 entries with a limit of 2: %v", err)
	}
	if _, err := Normalize(Rules{Deny: []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("3 entries with a limit of 2: %v, want ErrInvalid", err)
	}
}
