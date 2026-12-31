package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
)

// F5-08 / F21-11: the last applied capability policy holds across a restart while Paperboat is
// unreachable; another installation generation's file is ignored; the first server answer wins,
// including one that turns a capability off.
func TestMachineCapabilitiesPersistAcrossRestartForThisInstallationOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "machine-capabilities.json")
	first := newMachineCapabilityController(nil)
	first.Persist(path, 4)
	if first.Enabled("ssh.v1") {
		t.Fatal("a fresh installation opened managed SSH before any policy")
	}
	on := machineCapabilityPolicy{Schema: machineCapabilitiesSchemaV1, Desired: machineCapabilitySelection{Terminal: true, ManagedSSH: true}}
	if err := first.Apply(context.Background(), on); err != nil {
		t.Fatal(err)
	}

	restarted := newMachineCapabilityController(nil)
	restarted.Persist(path, 4)
	if !restarted.Enabled("ssh.v1") || !restarted.Enabled("terminal.v1") || restarted.Enabled("file-transfer.v1") {
		t.Fatal("a restart did not keep the last applied policy")
	}

	otherInstallation := newMachineCapabilityController(nil)
	otherInstallation.Persist(path, 5)
	if otherInstallation.Enabled("ssh.v1") {
		t.Fatal("a policy saved by another installation generation was used")
	}

	off := machineCapabilityPolicy{Schema: machineCapabilitiesSchemaV1, Desired: machineCapabilitySelection{Terminal: true}}
	if err := restarted.Apply(context.Background(), off); err != nil {
		t.Fatal(err)
	}
	if restarted.Enabled("ssh.v1") {
		t.Fatal("the server turning managed SSH off did not win over the saved policy")
	}
	again := newMachineCapabilityController(nil)
	again.Persist(path, 4)
	if again.Enabled("ssh.v1") {
		t.Fatal("the saved policy was not updated by the server's answer")
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	broken := newMachineCapabilityController(nil)
	broken.Persist(path, 4)
	if broken.Enabled("terminal.v1") {
		t.Fatal("an unreadable saved policy opened a gate")
	}
}

// A service turned off while an update hands over closes what the retired worker still runs of it: that one no longer
// reports to the server, so it follows what its successor saves, and never writes that file itself.
func TestARetiredWorkerFollowsTheServicesItsSuccessorIsToldToTurnOff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "machine-capabilities.json")
	on := machineCapabilityPolicy{Schema: machineCapabilitiesSchemaV1, Desired: machineCapabilitySelection{Exec: true, ManagedSSH: true, Files: true}}
	closed := make(chan machineCapabilitySelection, 8)
	old := newMachineCapabilityController(func(_ context.Context, _, next machineCapabilitySelection) error { closed <- next; return nil })
	old.Persist(path, 4)
	if err := old.Apply(t.Context(), on); err != nil {
		t.Fatal(err)
	}
	<-closed
	service := &runtimeObservationService{sender: &runtimeObservationSender{capabilitiesController: old}, timeout: time.Second}
	loopEnded := make(chan struct{})
	close(loopEnded)
	service.cancel, service.done = func() {}, loopEnded
	service.Retire(t.Context())

	next := newMachineCapabilityController(func(context.Context, machineCapabilitySelection, machineCapabilitySelection) error {
		return errors.New("the successor's own cleanup is not done yet")
	})
	next.Persist(path, 4)
	off := on
	off.Desired.Files, off.Desired.Exec = false, false
	_ = next.Apply(t.Context(), off)
	select {
	case got := <-closed:
		if got != off.Desired || old.Enabled("file-transfer.v1") || old.Enabled("exec.v1") || !old.Enabled("ssh.v1") {
			t.Fatalf("the retired worker applied %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the retired worker kept services running that were turned off")
	}
	if err := service.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// The limits on file transfers changed after an update handed over: the retired worker, which still moves files, kept the old
// ones until it exited. The services are the same, so only the limits differ in what its successor saves.
func TestARetiredWorkerFollowsTheFileTransferLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "machine-capabilities.json")
	services := machineCapabilityPolicy{Schema: machineCapabilitiesSchemaV1, Desired: machineCapabilitySelection{Files: true}}
	worker := func() *machineCapabilityController {
		c := newMachineCapabilityController(nil)
		c.transfers = filetransfer.NewPolicyStore(filetransfer.DefaultPolicy)
		c.Persist(path, 4)
		if err := c.Apply(t.Context(), services); err != nil {
			t.Fatal(err)
		}
		return c
	}
	old := worker()
	service := &runtimeObservationService{sender: &runtimeObservationSender{capabilitiesController: old}, timeout: time.Second}
	loopEnded := make(chan struct{})
	close(loopEnded)
	service.cancel, service.done = func() {}, loopEnded
	service.Retire(t.Context())

	next := worker()
	limits := filetransfer.DefaultPolicy
	limits.Revision, limits.MaxConcurrentTransfers, limits.RetentionSeconds = "changed", 1, 3600
	if err := next.transfers.Update(limits); err != nil {
		t.Fatal(err)
	}
	if err := next.Apply(t.Context(), services); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); old.transfers.Current() != limits; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the retired worker has %+v", old.transfers.Current())
		}
	}
	for _, broken := range []string{"{", `{"installation_generation":4,"desired":{"files":true}}`} {
		if err := os.WriteFile(path, []byte(broken), 0o600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * retiredPolicyPoll)
		if old.transfers.Current() != limits || !old.Enabled("file-transfer.v1") {
			t.Fatalf("the file %q changed the retired worker: %+v", broken, old.transfers.Current())
		}
	}
	if err := service.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}
