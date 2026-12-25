package tunnellease

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

type reachStub struct{}

func (reachStub) Error() string           { return "stub" }
func (reachStub) DiagnosticReach() string { return "no_path" }

type pathSession struct{ NativePrivateSession }

func (pathSession) Path() string { return "regional_relay" }

// The machine page words a failed dial from these typed answers, never from error text.
func TestNativePrivateTCPFailureNamesWhyTheMachineWasNotReached(t *testing.T) {
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	for name, tc := range map[string]struct {
		err     error
		reached bool
		cause   errorreport.ReachCause
	}{
		"grant refused": {nativePrivateTCPFailed(context.Background(), "grant_issue", &api.APIError{Status: http.StatusForbidden}), false, errorreport.ReachGrantRefused},
		"timeout":       {nativePrivateTCPFailed(expired, "peer_connect", errors.New("slow")), false, errorreport.ReachTimeout},
		"typed cause":   {nativePrivateTCPFailed(context.Background(), "peer_connect", reachStub{}), false, errorreport.ReachNoPath},
		"no cause":      {nativePrivateTCPFailed(context.Background(), "peer_connect", errors.New("other")), false, ""},
		"service down":  {nativePrivateTCPFailed(context.Background(), "target_connect", errors.New("refused")), true, ""},
	} {
		if reached, cause := errorreport.MachineReach(tc.err); reached != tc.reached || cause != tc.cause {
			t.Errorf("%s: reached %v cause %q; want %v %q", name, reached, cause, tc.reached, tc.cause)
		}
	}
	if got := (&nativePrivateTCPConnection{session: pathSession{}}).Path(); got != "regional_relay" {
		t.Errorf("path %q", got)
	}
	if got := (&nativePrivateTCPConnection{session: &nativePrivateTestSession{}}).Path(); got != "unknown" {
		t.Errorf("path of a session that cannot say: %q", got)
	}
}
