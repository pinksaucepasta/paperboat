//go:build darwin || linux || windows

package runtime

import (
	"errors"
	"sync"
	"testing"
	"time"

	runtimeidentity "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents/eventstest"
)

// Managed SSH never turns itself off silently: a missing or incomplete SSH target is logged once per reason.
func TestManagedSSHOffIsLoggedOncePerReason(t *testing.T) {
	var mu sync.Mutex
	var warnings []string
	oldWarn := warnManagedSSH
	warnManagedSSH = func(message string, _ ...any) { mu.Lock(); warnings = append(warnings, message); mu.Unlock() }
	t.Cleanup(func() { warnManagedSSH = oldWarn; lastManagedSSHOff = sync.Map{} })
	lastManagedSSHOff = sync.Map{}
	_, subscriptions, _ := eventstest.Start(t, time.Hour, machineevents.TopicMachineAccess)
	start := func(registration runtimeidentity.Registration) error {
		_, _, err := newProductionManagedSSH("https://example.test", nil, registration, func() (runtimeidentity.Registration, error) { return registration, nil }, revocationTestAuth{}, testManagedSSHCASets(t), 1, 0, newMachineCapabilityController(nil), subscriptions[0], nil)
		return err
	}
	none := runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 1}
	for range 2 {
		if err := start(none); err != nil {
			t.Fatalf("no SSH target: %v", err)
		}
	}
	half := runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 1, SSHPort: 22}
	if err := start(half); !errors.Is(err, ErrManagedSSHUnavailable) {
		t.Fatalf("incomplete SSH target error = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(warnings) != 2 {
		t.Fatalf("warnings = %q; want one per reason (no target, incomplete target)", warnings)
	}
}
