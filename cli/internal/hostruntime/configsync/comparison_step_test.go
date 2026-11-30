package configsync

import (
	"errors"
	"fmt"
	"testing"
)

// The host logs which comparison step failed (never the error text); a stale comparison stays stale when named.
func TestComparisonStepNamesFirstFailedStep(t *testing.T) {
	if ComparisonStep("fetch", nil) != nil {
		t.Fatal("nil error was wrapped")
	}
	err := ComparisonStep("local_digest", ErrConflictComparisonStale)
	if !errors.Is(err, ErrConflictComparisonStale) || err.Error() != ErrConflictComparisonStale.Error() {
		t.Fatalf("named stale error lost its identity: %v", err)
	}
	outer := ComparisonStep("repository", fmt.Errorf("wrapped: %w", err))
	if got := ComparisonFailedStep(outer); got != "local_digest" {
		t.Fatalf("step = %q, want the innermost local_digest", got)
	}
	if got := ComparisonFailedStep(errors.New("plain")); got != "unknown" {
		t.Fatalf("unnamed step = %q, want unknown", got)
	}
}
