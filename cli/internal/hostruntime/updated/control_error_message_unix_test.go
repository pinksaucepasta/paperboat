//go:build darwin || linux

package updated

import "testing"

func TestActivationPendingMessageMatchesSentinel(t *testing.T) {
	if boundedControlErrorMessage(ErrActivationPending) != activationPendingMessage {
		t.Fatalf("sentinel text %q drifted from activationPendingMessage", ErrActivationPending.Error())
	}
}
