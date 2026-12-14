package accessrules

import (
	"errors"
	"fmt"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
)

func TestEntriesFollowCentralLimit(t *testing.T) {
	limit := limits.Teams().IPRuleEntries
	entries := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("10.0.%d.%d", i/256, i%256)
		}
		return out
	}
	if _, err := Normalize(Rules{Allow: entries(limit)}); err != nil {
		t.Fatalf("%d entries with a limit of %d: %v", limit, limit, err)
	}
	if _, err := Normalize(Rules{Deny: entries(limit + 1)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("%d entries with a limit of %d: %v, want ErrInvalid", limit+1, limit, err)
	}
}
