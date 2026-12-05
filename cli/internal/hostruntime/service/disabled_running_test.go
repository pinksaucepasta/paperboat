package service

import (
	"context"
	"path/filepath"
	"testing"
)

// windowsLikeController refuses to start a disabled service, as WindowsController.Start does.
type windowsLikeController struct{ *fakeNativeController }

func (c windowsLikeController) Start(ctx context.Context, path string) error {
	if !c.snapshot().Enabled {
		return ErrInvalidDefinition
	}
	return c.fakeNativeController.Start(ctx, path)
}

func disabledRunningComponent(t *testing.T) (*NativeTransactionalComponent, *fakeNativeController) {
	t.Helper()
	component, control := restoreTestComponent(t, HostdKind, false)
	control.status.Enabled = false // StartupType Disabled while still Running (update matrix S10)
	component.controller = windowsLikeController{control}
	return component, control
}

// Update matrix S10 (Windows): every Paperboat service Disabled while Running made pb install / pb update --from fail
// before any change, because the lifecycle capture rejected the state.
func TestLifecycleCapturesADisabledRunningService(t *testing.T) {
	component, _ := disabledRunningComponent(t)
	if err := component.installer.publishDefinitionBytes([]byte("hostd")); err != nil {
		t.Fatal(err)
	}
	manager, err := NewLifecycleManager(LifecycleConfig{StateRoot: filepath.Join(t.TempDir(), "state"), Components: []TransactionalComponent{component}})
	if err != nil {
		t.Fatal(err)
	}
	statuses, err := manager.Inspect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := statuses[0]; got.Enabled || !got.Running {
		t.Fatalf("captured %+v, want disabled and running", got)
	}
}

func TestRestoreOfADisabledRunningBaselineKeepsItRunningAndDisabled(t *testing.T) {
	component, control := disabledRunningComponent(t)
	control.status = NativeControllerStatus{Registered: true}
	baseline := NativeComponentStatus{ID: HostdKind, Installed: true, Running: true, Ready: true, Definition: []byte("old hostd")}
	if err := component.Restore(context.Background(), baseline); err != nil {
		t.Fatal(err)
	}
	if got := control.snapshot(); got.Enabled || !got.Running {
		t.Fatalf("after restore: %+v, want disabled and running", got)
	}
}

func TestKeepDisabledAfterReplacement(t *testing.T) {
	for _, running := range []bool{true, false} {
		component, control := disabledRunningComponent(t)
		control.status = NativeControllerStatus{Registered: true, Enabled: true, Running: true, Ready: true} // as the replacement left it
		manager, err := NewLifecycleManager(LifecycleConfig{StateRoot: filepath.Join(t.TempDir(), "state"), Components: []TransactionalComponent{component}})
		if err != nil {
			t.Fatal(err)
		}
		before := []NativeComponentStatus{{ID: HostdKind, Installed: true, Running: running, Definition: []byte("old")}}
		if err := manager.KeepDisabled(context.Background(), before); err != nil {
			t.Fatal(err)
		}
		if got := control.snapshot(); got.Enabled || !got.Running {
			t.Fatalf("running before=%v: after %+v", running, got)
		}
	}
}
