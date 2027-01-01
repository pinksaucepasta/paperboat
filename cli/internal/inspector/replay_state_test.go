package inspector

import "testing"

// A replayed binary response is reported complete, not unsupported.
func TestReplayResponseStateIsCompleteForBinary(t *testing.T) {
	if got := responseCaptureState(false); got != StateComplete {
		t.Fatalf("state = %q", got)
	}
	if got := responseCaptureState(true); got != StateTruncated {
		t.Fatalf("truncated state = %q", got)
	}
}
