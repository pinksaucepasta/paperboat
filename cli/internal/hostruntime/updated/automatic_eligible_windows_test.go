//go:build windows

package updated

import (
	"context"
	"testing"
)

// The package's automatic-update tests run on a machine the automatic updater acts on; the test below opts out.
func init() {
	windowsAutomaticEligible = func(string, string) bool { return true }
	windowsDaemonAwaitingEnrollment = func(context.Context, WindowsConfig) bool { return false }
}

// A stopped or disabled Windows machine is left as it is by the automatic updater (user decision 2026-12-07): no
// download, no failure, checked again soon.
func TestWindowsAutomaticCheckLeavesAnIneligibleMachine(t *testing.T) {
	previous := windowsAutomaticEligible
	windowsAutomaticEligible = func(string, string) bool { return false }
	t.Cleanup(func() { windowsAutomaticEligible = previous })
	c := &windowsController{config: WindowsConfig{StateRoot: t.TempDir(), AutomaticChecks: true}, activeVersion: "2026.10.08.1", handoff: make(chan struct{})}
	result, err := c.automaticCheck(context.Background())
	if err != nil || !result.Deferred || result.Version != "2026.10.08.1" || result.Updated {
		t.Fatalf("ineligible machine: %+v, %v; want deferred with the active version", result, err)
	}
}

// A signed-out, revoked or never-paired Windows machine (its daemon awaits enrollment) is left as Unix leaves it.
func TestWindowsAutomaticCheckLeavesASignedOutMachine(t *testing.T) {
	previous := windowsDaemonAwaitingEnrollment
	windowsDaemonAwaitingEnrollment = func(context.Context, WindowsConfig) bool { return true }
	t.Cleanup(func() { windowsDaemonAwaitingEnrollment = previous })
	c := &windowsController{config: WindowsConfig{StateRoot: t.TempDir(), AutomaticChecks: true}, activeVersion: "2026.10.08.1", handoff: make(chan struct{})}
	result, err := c.automaticCheck(context.Background())
	if err != nil || !result.Deferred || result.Updated {
		t.Fatalf("signed-out machine: %+v, %v; want deferred", result, err)
	}
}
