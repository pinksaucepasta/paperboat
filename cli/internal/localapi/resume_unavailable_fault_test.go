package localapi

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

// GO-6I: a resume the daemon cannot honour is the designed resume_unavailable answer, not a stream failure.
func TestResumeUnavailableIsExpectedRejection(t *testing.T) {
	f := errorreport.ProjectFault(context.Background(), "paperboatd", "peer_stream", "stream_open", "native_private_failed", ResumeUnavailableError{})
	if f.Outcome != "rejected" || f.Severity != "warning" {
		t.Fatalf("resume_unavailable projected as %s/%s cause %s, want rejected/warning", f.Outcome, f.Severity, f.Cause)
	}
	real := errorreport.ProjectFault(context.Background(), "paperboatd", "peer_stream", "stream_open", "native_private_failed", errors.New("dial failed"))
	if real.Outcome != "failed" || real.Severity != "error" {
		t.Fatalf("a genuine stream failure projected as %s/%s, want failed/error", real.Outcome, real.Severity)
	}
}
