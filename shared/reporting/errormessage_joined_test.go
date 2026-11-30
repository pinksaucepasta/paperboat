package reporting

import (
	"errors"
	"strings"
	"testing"
)

type stepFailure struct{ causes []error }

func (e stepFailure) Error() string   { return "removing the Paperboat installation failed" }
func (e stepFailure) Unwrap() []error { return e.causes }

// A step failure that joins its causes keeps its first cause in the reported text: the uninstall support events
// read only "removing the Paperboat installation failed", without systemctl's reason under it.
func TestRawErrorTextFollowsTheFirstJoinedCause(t *testing.T) {
	err := stepFailure{causes: []error{errors.New("systemctl exit 1: Job canceled"), errors.New("cleanup failed")}}
	if text := RawErrorText(err); !strings.Contains(text, "removing the Paperboat installation failed: systemctl exit 1: Job canceled") {
		t.Fatalf("text = %q", text)
	}
}
