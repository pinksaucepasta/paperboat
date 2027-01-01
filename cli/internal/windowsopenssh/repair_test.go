package windowsopenssh

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func winSSHRepairConfig(t *testing.T) (Config, *fakeRunner) {
	t.Helper()
	root := t.TempDir()
	runner := &fakeRunner{}
	return Config{
		Platform: "windows", InstallRoot: filepath.Join(root, "OpenSSH"), StateRoot: filepath.Join(root, "state"),
		ApprovedVersion: ApprovedVersion, ExpectedPublisher: "Microsoft", Port: 38222,
		ServiceName: ServiceName, ServiceExecutable: filepath.Join(root, "pb.exe"), Runner: runner,
	}, runner
}

func winSSHStubInventory(t *testing.T, record InventoryRecord, err error) {
	t.Helper()
	original := collectInventoryFunc
	collectInventoryFunc = func(context.Context, Config) (InventoryRecord, error) { return record, err }
	t.Cleanup(func() { collectInventoryFunc = original })
}

func winSSHAssertNoRepairWrites(t *testing.T, config Config, runner *fakeRunner) {
	t.Helper()
	if len(runner.calls) != 0 {
		t.Fatalf("refused repair ran commands %#v, want none", runner.calls)
	}
	for _, path := range []string{config.StateRoot, config.InstallRoot} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("refused repair wrote %s (err=%v)", path, err)
		}
	}
}

// A winget registration with no binary behind it classifies as conflicting;
// Repair must refuse it before provisioning or setting anything up.
func TestWinSSHRepairRefusesConflictingInstallWithoutWrites(t *testing.T) {
	config, runner := winSSHRepairConfig(t)
	winSSHStubInventory(t, InventoryRecord{WingetRegistered: true, WingetVersion: ApprovedVersion}, nil)

	result, err := Repair(context.Background(), config)
	if !errors.Is(err, ErrRepairFailed) || !errors.Is(err, ErrConflictingInstall) {
		t.Fatalf("error = %v, want ErrRepairFailed wrapping ErrConflictingInstall", err)
	}
	if result.Inventory.Class != InstallationConflicting {
		t.Fatalf("inventory class = %q, want %q", result.Inventory.Class, InstallationConflicting)
	}
	if !result.Inventory.Record.WingetRegistered || result.Inventory.Record.WingetVersion != ApprovedVersion {
		t.Fatalf("inventory record not preserved: %#v", result.Inventory.Record)
	}
	if result.SetupResult != (SetupResult{}) || !reflect.DeepEqual(result.Health, ServiceHealth{}) {
		t.Fatalf("refused repair returned setup/health state: %#v", result)
	}
	winSSHAssertNoRepairWrites(t, config, runner)
}

// An inventory failure joins ErrRepairFailed and the cause, returns nothing, writes nothing.
func TestWinSSHRepairJoinsInventoryFailureWithoutWrites(t *testing.T) {
	config, runner := winSSHRepairConfig(t)
	boom := errors.New("winSSH inventory collection failed")
	winSSHStubInventory(t, InventoryRecord{}, boom)

	result, err := Repair(context.Background(), config)
	if !errors.Is(err, ErrRepairFailed) || !errors.Is(err, boom) {
		t.Fatalf("error = %v, want ErrRepairFailed wrapping the inventory cause", err)
	}
	if !reflect.DeepEqual(result, RepairResult{}) {
		t.Fatalf("result = %#v, want zero on inventory failure", result)
	}
	winSSHAssertNoRepairWrites(t, config, runner)
}

// A PaperboatSshd running a foreign image is refused by ownership before the
// conflicting-class branch, and nothing is written.
func TestWinSSHRepairRefusesForeignServiceWithoutWrites(t *testing.T) {
	config, runner := winSSHRepairConfig(t)
	foreign := `"C:\Program Files\Foreign\pb.exe" daemon __windows-sshd-service`
	winSSHStubInventory(t, InventoryRecord{PaperboatService: ServiceRecord{
		Name: ServiceName, Exists: true, State: "Running", PathName: foreign, StartName: "LocalSystem",
	}}, nil)

	result, err := Repair(context.Background(), config)
	if !errors.Is(err, ErrRepairFailed) || !errors.Is(err, ErrServiceOwnership) {
		t.Fatalf("error = %v, want ErrRepairFailed wrapping ErrServiceOwnership", err)
	}
	if errors.Is(err, ErrConflictingInstall) {
		t.Fatalf("error = %v, foreign-service refusal must precede the conflicting-class refusal", err)
	}
	if !strings.Contains(err.Error(), `C:\Program Files\Foreign\pb.exe`) {
		t.Fatalf("refusal does not name the foreign image: %v", err)
	}
	if result.Inventory.Class != InstallationConflicting || result.Inventory.Record.PaperboatService.PathName != foreign {
		t.Fatalf("inventory not preserved: %#v", result.Inventory)
	}
	if result.SetupResult != (SetupResult{}) || !reflect.DeepEqual(result.Health, ServiceHealth{}) {
		t.Fatalf("refused repair returned setup/health state: %#v", result)
	}
	winSSHAssertNoRepairWrites(t, config, runner)
}
