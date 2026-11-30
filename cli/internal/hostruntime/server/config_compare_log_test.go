package server

import (
	"errors"
	"fmt"
	"syscall"
	"testing"
)

func TestInnermostFollowsWrapChain(t *testing.T) {
	root := syscall.EACCES
	if got := innermost(fmt.Errorf("a: %w", fmt.Errorf("b: %w", root))); !errors.Is(got, root) || got != error(root) {
		t.Fatalf("innermost = %v, want %v", got, root)
	}
	logComparisonFailure(nil) // no record, no panic
	logComparisonFailure(fmt.Errorf("x: %w", root))
}
