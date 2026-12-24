//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"testing"
)

func TestMachineCapabilityControllerClosesAdmissionBeforeCleanup(t *testing.T) {
	controller := newMachineCapabilityController(nil)
	if controller.Enabled("terminal.v1") {
		t.Fatal("terminal admission must remain closed before authenticated policy")
	}
	enabled := machineCapabilitySelection{Terminal: true, Exec: true, ManagedSSH: true, Files: true, TunnelManage: true, PrivateAccess: true}
	if err := controller.Apply(context.Background(), machineCapabilityPolicy{Schema: machineCapabilitiesSchemaV1, Desired: enabled}); err != nil {
		t.Fatal(err)
	}
	if !controller.Enabled("ssh.v1") || !controller.Enabled("exec.v1") || !controller.Enabled("private.access.v1") {
		t.Fatal("applied policy did not gate capabilities")
	}
	if controller.Enabled("unknown.v1") || !controller.Enabled("config.compare.v1") || !controller.Enabled("recording.v1") || !controller.Enabled("inspector.v1") {
		t.Fatal("unknown capabilities must stay closed; config compare, recording and the inspector are not policy services")
	}

	cleanupStarted := false
	controller.SetReconciler(func(_ context.Context, previous, next machineCapabilitySelection) error {
		cleanupStarted = true
		if controller.Enabled("terminal.v1") {
			t.Error("new terminal admission remained open during disable cleanup")
		}
		if !previous.Terminal || next.Terminal || !next.Exec {
			t.Error("reconciler received incorrect transition")
		}
		return nil
	})
	execOnly := enabled
	execOnly.Terminal = false
	if err := controller.Apply(context.Background(), machineCapabilityPolicy{Schema: machineCapabilitiesSchemaV1, Desired: execOnly}); err != nil {
		t.Fatal(err)
	}
	if !cleanupStarted || controller.Enabled("terminal.v1") || !controller.Enabled("exec.v1") {
		t.Fatal("a policy turning terminal off (exec on) was not applied per service")
	}
}

func TestMachineCapabilityControllerRetriesFailedCleanup(t *testing.T) {
	controller := newMachineCapabilityController(nil)
	enabled := machineCapabilitySelection{Terminal: true}
	if err := controller.Apply(context.Background(), machineCapabilityPolicy{Schema: machineCapabilitiesSchemaV1, Desired: enabled}); err != nil {
		t.Fatal(err)
	}
	controller.SetReconciler(func(context.Context, machineCapabilitySelection, machineCapabilitySelection) error {
		return errors.New("cleanup failed")
	})
	off := machineCapabilityPolicy{Schema: machineCapabilitiesSchemaV1}
	if err := controller.Apply(context.Background(), off); err == nil {
		t.Fatal("expected cleanup failure")
	}
	if controller.Enabled("terminal.v1") {
		t.Fatal("a failed cleanup reopened admission")
	}
	retried := false
	controller.SetReconciler(func(_ context.Context, previous, desired machineCapabilitySelection) error {
		retried = true
		if previous != desired || desired != (machineCapabilitySelection{}) {
			t.Fatalf("the retry of a policy already in force: previous=%#v desired=%#v", previous, desired)
		}
		return nil
	})
	if err := controller.Apply(context.Background(), off); err != nil || !retried {
		t.Fatalf("same policy did not retry the cleanup: err=%v retried=%v", err, retried)
	}
	if err := controller.Apply(context.Background(), machineCapabilityPolicy{Schema: "other"}); err == nil {
		t.Fatal("a policy of another schema was applied")
	}
}
