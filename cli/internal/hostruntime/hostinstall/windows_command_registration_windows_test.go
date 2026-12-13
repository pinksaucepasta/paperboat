//go:build windows

package hostinstall

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// machineFakes is what the replaced machine-wide steps (machine PATH, Windows Firewall) were asked to do.
type machineFakes struct {
	pathAdded, pathRemoved       []string
	firewallAllowed              []string
	firewallRemovals             int
	allowFirewallErr, ensurePath error
}

// fakeMachineIntegration keeps a test off the runner's real machine PATH and firewall rules.
func fakeMachineIntegration(t *testing.T) *machineFakes {
	t.Helper()
	fakes := &machineFakes{}
	ensure, remove, allow, removeRules := ensureMachinePath, removeMachinePath, allowFirewall, removeFirewall
	t.Cleanup(func() {
		ensureMachinePath, removeMachinePath, allowFirewall, removeFirewall = ensure, remove, allow, removeRules
	})
	ensureMachinePath = func(dir string) error { fakes.pathAdded = append(fakes.pathAdded, dir); return fakes.ensurePath }
	removeMachinePath = func(dir string) error { fakes.pathRemoved = append(fakes.pathRemoved, dir); return nil }
	allowFirewall = func(_ context.Context, program string) error {
		fakes.firewallAllowed = append(fakes.firewallAllowed, program)
		return fakes.allowFirewallErr
	}
	removeFirewall = func(context.Context) error { fakes.firewallRemovals++; return nil }
	return fakes
}

// L1/L2: an install puts the installed pb.exe's folder on the machine PATH and allows pb.exe through Windows Firewall
// (the one-service rewrite dropped both: pb was not found in a new shell and inbound connections were blocked).
func TestWindowsInstallPutsPbOnThePathAndAllowsItThroughTheFirewall(t *testing.T) {
	_, fakes := sandboxInstall(t)
	binary := WindowsBinaryPath()
	if err := InstallService(context.Background(), sandboxRequest()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fakes.machine.pathAdded, []string{filepath.Dir(binary)}) || !slices.Equal(fakes.machine.firewallAllowed, []string{binary}) {
		t.Fatalf("PATH %v, firewall %v; want %s and %s", fakes.machine.pathAdded, fakes.machine.firewallAllowed, filepath.Dir(binary), binary)
	}
	if len(fakes.machine.pathRemoved) != 0 || fakes.machine.firewallRemovals != 0 {
		t.Fatalf("a successful install removed PATH %v / %d firewall groups", fakes.machine.pathRemoved, fakes.machine.firewallRemovals)
	}
}

// A first install that fails later takes its PATH entry and firewall group back; a reinstall that fails keeps the
// previous install's (the same path), and a firewall refusal names the step and the remedy.
func TestFailedWindowsInstallUndoesItsPathEntryAndFirewallRule(t *testing.T) {
	_, fakes := sandboxInstall(t)
	notReady := errors.New("paperboatd did not answer")
	waitPaperboatReady = func(context.Context, time.Duration) error { return notReady }
	if err := InstallService(context.Background(), sandboxRequest()); !errors.Is(err, notReady) {
		t.Fatalf("InstallService = %v", err)
	}
	if want := []string{filepath.Dir(WindowsBinaryPath())}; !slices.Equal(fakes.machine.pathRemoved, want) || fakes.machine.firewallRemovals != 1 {
		t.Fatalf("after a failed first install: PATH removed %v, firewall removals %d", fakes.machine.pathRemoved, fakes.machine.firewallRemovals)
	}
}

func TestFailedWindowsReinstallKeepsThePreviousPathEntryAndFirewallRule(t *testing.T) {
	manager, fakes := sandboxInstall(t)
	installPreviousPaperboat(t, manager)
	notReady := errors.New("paperboatd did not answer")
	readyCalls := 0
	waitPaperboatReady = func(context.Context, time.Duration) error {
		if readyCalls++; readyCalls == 1 {
			return notReady
		}
		return nil
	}
	if err := InstallService(context.Background(), sandboxRequest()); !errors.Is(err, notReady) {
		t.Fatalf("InstallService = %v", err)
	}
	if len(fakes.machine.pathRemoved) != 0 || fakes.machine.firewallRemovals != 0 {
		t.Fatalf("a failed reinstall removed PATH %v / %d firewall groups the previous install owns", fakes.machine.pathRemoved, fakes.machine.firewallRemovals)
	}
}

func TestWindowsInstallNamesAFirewallFailure(t *testing.T) {
	_, fakes := sandboxInstall(t)
	fakes.machine.allowFirewallErr = errors.New("powershell refused")
	err := InstallService(context.Background(), sandboxRequest())
	if err == nil || !strings.Contains(err.Error(), "allowing pb through Windows Firewall") || !strings.Contains(err.Error(), "powershell refused") {
		t.Fatalf("InstallService = %v; want the firewall step named", err)
	}
}

// D3: Uninstall waits until SCM no longer lists the services it deleted, and never reports success while one remains.
func TestWaitWindowsServicesGone(t *testing.T) {
	polls := 0
	present := func() []string {
		if polls++; polls < 3 {
			return []string{"Paperboat", "PaperboatSshd"}
		}
		return nil
	}
	if err := waitWindowsServicesGone(context.Background(), present, time.Second, time.Millisecond); err != nil || polls != 3 {
		t.Fatalf("present then gone: %v after %d polls", err, polls)
	}
	stuck := func() []string { return []string{"PaperboatSshd"} }
	err := waitWindowsServicesGone(context.Background(), stuck, 30*time.Millisecond, time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "PaperboatSshd") {
		t.Fatalf("a service that never goes: %v; want an error naming it", err)
	}
}

// D1: the elevated bridge that waits for the uninstall may itself run the installed pb.exe: never selected.
func TestInstalledImageCandidatesNeverSelectAnAncestor(t *testing.T) {
	processes := []windowsProcess{
		{id: 10, parent: 9, exe: "pb.exe"}, // self
		{id: 9, parent: 8, exe: "PB.EXE"},  // parent
		{id: 8, parent: 1, exe: "pb.exe"},  // grandparent
		{id: 20, parent: 1, exe: "pb.exe"}, // unrelated
		{id: 21, parent: 8, exe: "pb.exe"}, // a sibling of the parent
		{id: 22, parent: 1, exe: "other.exe"},
		{id: 1, parent: 1, exe: "services.exe"}, // a parent cycle must end
	}
	if got := installedImageCandidates(processes, 10, "pb.exe"); !slices.Equal(got, []uint32{20, 21}) {
		t.Fatalf("candidates = %v; want [20 21]", got)
	}
}
