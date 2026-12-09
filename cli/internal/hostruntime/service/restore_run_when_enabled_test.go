package service

import (
	"context"
	"errors"
	"testing"
)

func restoreTestComponent(t *testing.T, kind string, runWhenEnabled bool) (*NativeTransactionalComponent, *fakeNativeController) {
	t.Helper()
	control := &fakeNativeController{status: NativeControllerStatus{Registered: true, Enabled: true, Running: true, Ready: true}}
	arguments := map[string]string{UpdaterKind: "__runtime-updated", HostdKind: "__runtime-hostd"}
	installer, err := New(Config{Platform: "linux", Kind: kind, Generation: testGeneration(kind), ConfigRoot: t.TempDir(), Executable: executable(t), User: "root", Group: "root", Arguments: []string{"daemon", arguments[kind]}, Controller: control})
	if err != nil {
		t.Fatal(err)
	}
	component, err := NewNativeTransactionalComponent(NativeTransactionalComponentConfig{Installer: installer, Controller: control, RunWhenEnabled: runWhenEnabled})
	if err != nil {
		t.Fatal(err)
	}
	return component, control
}

// G-25 Linux #3: the baseline of a `pb update --from` was captured while systemd was between two restarts of the
// updater (it exits on purpose to reread a recovered installation), so it recorded the enabled updater as stopped and
// the rollback stopped it for good: `pb update status` said updater_restarting until a reinstall.
func TestRestoreStartsAnEnabledUpdaterCapturedBetweenRestarts(t *testing.T) {
	updater, control := restoreTestComponent(t, UpdaterKind, true)
	baseline := NativeComponentStatus{ID: UpdaterKind, Installed: true, Enabled: true, Running: false, Definition: []byte("old updater")}
	if err := updater.Restore(context.Background(), baseline); err != nil {
		t.Fatal(err)
	}
	if got := control.snapshot(); !got.Running || !got.Enabled || control.stop != 0 {
		t.Fatalf("updater after restore: %+v, stops=%d", got, control.stop)
	}
}

func TestRestoreKeepsADisabledUpdaterStopped(t *testing.T) {
	updater, control := restoreTestComponent(t, UpdaterKind, true)
	baseline := NativeComponentStatus{ID: UpdaterKind, Installed: true, Definition: []byte("old updater")}
	if err := updater.Restore(context.Background(), baseline); err != nil {
		t.Fatal(err)
	}
	if got := control.snapshot(); got.Running || got.Enabled {
		t.Fatalf("disabled updater after restore: %+v", got)
	}
}

// Other roles keep the exact captured running state (an enabled hostd generation the baseline saw stopped stays so).
func TestRestoreKeepsCapturedStateWithoutRunWhenEnabled(t *testing.T) {
	hostd, control := restoreTestComponent(t, HostdKind, false)
	baseline := NativeComponentStatus{ID: HostdKind, Installed: true, Enabled: true, Definition: []byte("old hostd")}
	if err := hostd.Restore(context.Background(), baseline); err != nil {
		t.Fatal(err)
	}
	if got := control.snapshot(); got.Running {
		t.Fatalf("hostd after restore: %+v", got)
	}
}

func TestHostLifecycleManagerRestoresTheUpdaterRunningWhenEnabled(t *testing.T) {
	root := t.TempDir()
	newInstaller := func(kind, argument string) *Installer {
		installer, err := New(Config{Platform: "linux", Kind: kind, Generation: testGeneration(kind), ConfigRoot: root, Executable: executable(t), User: "root", Group: "root", Arguments: []string{"daemon", argument}, Controller: &fakeNativeController{}})
		if err != nil {
			t.Fatal(err)
		}
		return installer
	}
	manager, err := NewHostLifecycleManager(HostLifecycleConfig{StateRoot: root + "/lifecycle", Hostd: newInstaller(HostdKind, "__runtime-hostd"), Updater: newInstaller(UpdaterKind, "__runtime-updated")})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, component := range manager.components {
		native, ok := component.(*NativeTransactionalComponent)
		if !ok {
			continue
		}
		if native.id == UpdaterKind {
			found = true
			if !native.runWhenEnabled {
				t.Fatal("the updater is not restored running when enabled")
			}
		} else if native.id == HostdKind && native.runWhenEnabled {
			t.Fatal("hostd must keep its captured running state")
		}
	}
	if !found {
		t.Fatal("no updater component")
	}
}

// P-19 (G-25 Linux r20 #1): the same baseline, caught between two updater restarts, made the rollback itself fail:
// Restore started the updater, the check after it compared that with the baseline's "stopped" and called the restore
// unfinished, so the journal stayed and every later update said "installation not finished; rerun pb install".
func TestRollbackOfAnUpdaterCapturedBetweenRestartsFinishes(t *testing.T) {
	updater, control := restoreTestComponent(t, UpdaterKind, true)
	control.status = NativeControllerStatus{Registered: true}
	baseline := NativeComponentStatus{ID: UpdaterKind, Installed: true, Enabled: true, Running: false, Definition: []byte("old updater")}
	manager := &LifecycleManager{components: []TransactionalComponent{updater}}
	journal := lifecycleJournal{Operation: lifecycleRepair, Order: []string{UpdaterKind}, Before: []NativeComponentStatus{baseline}}
	if _, err := manager.rollbackKeeping(context.Background(), journal, ""); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if got := control.snapshot(); !got.Running || !got.Enabled {
		t.Fatalf("updater after rollback: %+v", got)
	}
	// The same rollback with an updater that will not start is not finished (Hydrogen review: an install or repair
	// rollback has no replacement proof, so the updater's own is the only one).
	exits := &exitsAtOnceUpdater{fakeTransactionalComponent: newRestoredFake(UpdaterKind, false)}
	exits.fail["start"] = errors.New("will not start")
	manager = &LifecycleManager{components: []TransactionalComponent{exits}}
	baseline.Definition = nil
	journal.Before = []NativeComponentStatus{baseline}
	if _, err := manager.rollbackKeeping(context.Background(), journal, ""); !errors.Is(err, ErrLifecycleUncertain) {
		t.Fatalf("a rollback that left the enabled updater down: err = %v", err)
	}
}

// exitsAtOnceUpdater runs whenever it is enabled; its restore starts a process that exits at once.
type exitsAtOnceUpdater struct{ *fakeTransactionalComponent }

func (*exitsAtOnceUpdater) RunsWhenEnabled() bool { return true }

func (u *exitsAtOnceUpdater) Restore(ctx context.Context, status NativeComponentStatus) error {
	status.Running, status.Ready = false, false
	return u.fakeTransactionalComponent.Restore(ctx, status)
}

// A role without RunWhenEnabled is still held to its exact baseline: a restore that leaves it running when the
// baseline had it stopped is not finished.
func TestRollbackStillChecksTheExactStateOfOtherRoles(t *testing.T) {
	hostd, control := restoreTestComponent(t, HostdKind, false)
	control.status = NativeControllerStatus{Registered: true}
	baseline := NativeComponentStatus{ID: HostdKind, Installed: true, Enabled: true, Running: false, Definition: []byte("old hostd")}
	if !restoredAs(hostd, baseline, baseline) {
		t.Fatal("an exact restore must match")
	}
	running := baseline
	running.Running, running.Ready = true, true
	if restoredAs(hostd, baseline, running) {
		t.Fatal("a hostd left running against a stopped baseline matched")
	}
	updater, _ := restoreTestComponent(t, UpdaterKind, true)
	disabled := NativeComponentStatus{ID: UpdaterKind, Installed: true, Definition: []byte("old updater")}
	running = disabled
	running.Running = true
	if restoredAs(updater, disabled, running) {
		t.Fatal("a disabled updater left running matched its stopped baseline")
	}
}

// An enabled updater that stops after the restore (or that the restore found already matching the stopped baseline)
// is started again before the rollback ends, and one that will not start fails the rollback loudly: taking its run
// state from the service manager must never report a rollback finished while the updater is down.
func TestRollbackProvesAnEnabledUpdaterRunsEvenWhenItsBaselineSaidStopped(t *testing.T) {
	updater, control := restoreTestComponent(t, UpdaterKind, true)
	baseline := NativeComponentStatus{ID: UpdaterKind, Installed: true, Enabled: true, Running: false, Definition: []byte("old updater")}
	if err := updater.Restore(context.Background(), baseline); err != nil {
		t.Fatal(err)
	}
	_ = control.Stop(context.Background(), "")
	journal := lifecycleJournal{Operation: lifecycleReplace, Order: []string{UpdaterKind}, Before: []NativeComponentStatus{baseline}}
	components := map[string]TransactionalComponent{UpdaterKind: updater}
	manager := &LifecycleManager{}
	if err := manager.keepRestoredRunning(context.Background(), journal, components, ""); err != nil {
		t.Fatal(err)
	}
	if got := control.snapshot(); !got.Running {
		t.Fatalf("updater left down after the rollback: %+v", got)
	}
	_ = control.Stop(context.Background(), "")
	control.startErr = errors.New("will not start")
	if err := manager.keepRestoredRunning(context.Background(), journal, components, ""); !errors.Is(err, ErrLifecycleUncertain) {
		t.Fatalf("an updater that will not start: err = %v", err)
	}
	disabled := baseline
	disabled.Enabled = false
	journal.Before = []NativeComponentStatus{disabled}
	if err := manager.keepRestoredRunning(context.Background(), journal, components, ""); err != nil {
		t.Fatalf("a disabled updater must stay stopped: %v", err)
	}
}
