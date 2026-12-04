//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
)

// A private-access binding is refused while the policy has private access off on this machine, on both dispatch paths
// (the validators run at admission and at every lease poll).
func TestNativePrivateGateFollowsPolicy(t *testing.T) {
	controller := newMachineCapabilityController(nil)
	current := gateNativePrivate(controller, func(context.Context, nativeprivate.Binding) error { return nil })
	if err := current(context.Background(), nativeprivate.Binding{}); !errors.Is(err, server.ErrNativePrivateBinding) {
		t.Fatalf("admitted before the policy turned private access on: %v", err)
	}
	if err := controller.Apply(context.Background(), machineCapabilityPolicy{Schema: machineCapabilitiesSchemaV1, Desired: machineCapabilitySelection{PrivateAccess: true}}); err != nil {
		t.Fatal(err)
	}
	if err := current(context.Background(), nativeprivate.Binding{}); err != nil {
		t.Fatalf("refused with private access on: %v", err)
	}
}
