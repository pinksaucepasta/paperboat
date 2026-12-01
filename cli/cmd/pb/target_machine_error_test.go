package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

const unreachableSentenceTail = "It may be offline, or its network or Paperboat service is not ready yet. Check that its Runtime is ready in `pb status`, then retry."

// G-12: an exec to an offline machine said "the target machine"; it now names the machine the command targeted, and
// keeps the rest of the sentence.
func TestUnreachableMachineMessageNamesTheTarget(t *testing.T) {
	refusal := &localapi.RemoteError{StatusCode: http.StatusServiceUnavailable, Code: "peer_transport_unavailable", Message: "private detail"}
	machine := api.UserMachine{ID: "machine-id-1", Alias: "peer-356a9e-4a00"}
	for name, err := range map[string]error{
		"exec":    withTargetUserMachine(&execNotStartedError{refusal}, machine),
		"connect": withTargetMachine(fmt.Errorf("connect to %q: %w", "peer-356a9e-4a00", refusal), "peer-356a9e-4a00"),
		"wrapped": fmt.Errorf("outer: %w", withTargetUserMachine(refusal, machine)),
	} {
		got := commandFailureMessage(err, classifyCommandFailure(err))
		want := "Paperboat could not reach peer-356a9e-4a00. " + unreachableSentenceTail
		if got != want {
			t.Errorf("%s: message = %q, want %q", name, got, want)
		}
		if strings.Contains(got, "private detail") || strings.Contains(got, "the target machine") {
			t.Errorf("%s: message = %q", name, got)
		}
		if !errors.As(err, new(*localapi.RemoteError)) {
			t.Errorf("%s: the marker must keep the cause reachable", name)
		}
	}
}

// A machine with no alias is named by its ID; with no name at all the old wording stays.
func TestUnreachableMachineMessageFallbacks(t *testing.T) {
	refusal := &localapi.RemoteError{StatusCode: http.StatusServiceUnavailable, Code: "peer_transport_unavailable"}
	if got := commandFailureMessage(withTargetUserMachine(refusal, api.UserMachine{ID: "machine-id-1"}), classifyCommandFailure(refusal)); !strings.Contains(got, "could not reach machine-id-1. ") {
		t.Errorf("ID fallback: %q", got)
	}
	if got := commandFailureMessage(withTargetUserMachine(refusal, api.UserMachine{}), classifyCommandFailure(refusal)); got != "Paperboat could not reach the target machine. "+unreachableSentenceTail {
		t.Errorf("no name: %q", got)
	}
}

// Another daemon code is not reworded, and a name with control characters never reaches the terminal.
func TestUnreachableMachineMessageOnlyForTransportRefusalAndIsPrintable(t *testing.T) {
	other := &localapi.RemoteError{StatusCode: http.StatusServiceUnavailable, Code: "peer_stream_unavailable"}
	if got := commandFailureMessage(withTargetMachine(other, "box"), classifyCommandFailure(other)); strings.Contains(got, "box") || !strings.Contains(got, "did not open the connection") {
		t.Errorf("stream refusal: %q", got)
	}
	refusal := &localapi.RemoteError{StatusCode: http.StatusServiceUnavailable, Code: "peer_transport_unavailable"}
	got := commandFailureMessage(withTargetMachine(refusal, "bo\x1b[31mx\n"), classifyCommandFailure(refusal))
	if strings.ContainsAny(got, "\x1b\n") || !strings.Contains(got, "could not reach bo[31mx.") {
		t.Errorf("control characters: %q", got)
	}
}
