package errorreport

import (
	"errors"
	"testing"
)

type unhashableJoin struct{ causes []error }

func (e unhashableJoin) Error() string   { return "joined" }
func (e unhashableJoin) Unwrap() []error { return e.causes }

type comparableStep struct{ cause error }

func (e comparableStep) Error() string { return "step failed" }
func (e comparableStep) Unwrap() error { return e.cause }

// A fresh Mac's host child crash-looped: a comparable step error wrapping an unhashable joined error panicked as a map
// key ("hash of unhashable type").
func TestHTTPAttemptObservedWalksAComparableWrapperOfAnUnhashableError(t *testing.T) {
	err := comparableStep{cause: unhashableJoin{causes: []error{errors.New("left out")}}}
	if HTTPAttemptObserved(err) {
		t.Fatal("a local failure was reported as an observed HTTP attempt")
	}
}
