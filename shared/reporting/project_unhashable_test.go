package reporting

import (
	"context"
	"testing"
)

// stepWrapper is comparable by type, but holding an error with a slice makes its value unhashable.
type stepWrapper struct{ cause error }

func (e stepWrapper) Error() string { return "step failed" }
func (e stepWrapper) Unwrap() error { return e.cause }

// A comparable wrapper around an unhashable error must still be projected: before, hashing it panicked and the
// recover turned the whole projection into "internal, error".
func TestProjectWalksAComparableWrapperOfAnUnhashableError(t *testing.T) {
	p := Project(stepWrapper{cause: stepFailure{causes: []error{context.DeadlineExceeded}}}, Options{})
	if p.Cause == "internal" {
		t.Fatalf("projection = %+v, want the wrapped deadline's cause", p)
	}
}
