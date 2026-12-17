package adminapi

import (
	"testing"
	"time"
)

// The guard bounds an unanswered macOS certificate dialog at 2 minutes and reports trust pending. OpTrust's handler
// deadline was the 2-minute default, so it fired first and the CLI got a failure instead of trust_pending.
func TestTrustHandlerOutlivesTheDialogBound(t *testing.T) {
	if opTimeout(OpTrust) <= 2*time.Minute {
		t.Fatalf("OpTrust handler deadline %v must exceed the guard's 2-minute dialog bound", opTimeout(OpTrust))
	}
}
