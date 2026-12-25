package tunnellease

import (
	"errors"
	"testing"
)

// Telemetry walks the error tree and never reads Error(), so the reason a target is refused must stay wrapped.
func TestOwnerSessionTargetRejectionKeepsCauseInTree(t *testing.T) {
	registry := &RuntimeOwnerSessionRegistry{}
	_, dispatchErr := registry.OwnerSessionDoneForTarget("account", "machine", "owner", OwnerSessionForeground, LeaseTarget{})
	_, _, registerErr := registry.RegisterMachineOwnerSession("machine", "", LeaseTarget{})
	for _, err := range []error{dispatchErr, registerErr} {
		if !errors.Is(err, ErrOwnerSessionBinding) || !errors.Is(err, ErrSessionInvalid) {
			t.Fatalf("sentinel or cause missing: %v", err)
		}
	}
}
