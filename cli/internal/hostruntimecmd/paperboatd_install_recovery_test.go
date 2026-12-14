package hostruntimecmd

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// hookedPlatform is fakePlatform with the Unix start hooks; its record read is refused, so a start that goes on past
// recovery ends there.
type hookedPlatform struct{ *fakePlatform }

func (hookedPlatform) prepareRootSide() error { return nil }
func (hookedPlatform) readInstall() (statedir.Install, error) {
	return statedir.Install{}, errors.New("record read")
}
func (hookedPlatform) checkStart(statedir.Install) error                { return nil }
func (hookedPlatform) containerMode() bool                              { return false }
func (hookedPlatform) started(context.Context, statedir.Install) []byte { return nil }
func (hookedPlatform) output() (io.Writer, io.Writer)                   { return io.Discard, io.Discard }
func (hookedPlatform) discardFirstStart()                               {}
func (hookedPlatform) enrollmentConfirmed()                             {}

var _ platformHooks = hookedPlatform{}

// paperboatd undoes a killed pb install before it reads the install record, then restarts on the restored binary;
// a failed undo is logged and this version serves on.
func TestPaperboatdUndoesAKilledInstallBeforeReadingTheRecord(t *testing.T) {
	previous := recoverInterruptedInstall
	t.Cleanup(func() { recoverInterruptedInstall = previous })

	recoverInterruptedInstall = func(context.Context) (bool, error) { return true, nil }
	platform := &fakePlatform{root: true}
	if code := RunPaperboatd(t.Context(), hookedPlatform{platform}); code != 1 || !slices.Contains(platform.calls, "restart") {
		t.Fatalf("exit %d, calls %v: a restored install must restart paperboatd", code, platform.calls)
	}

	// Part of it came back and the rest failed: what came back runs now, the next start retries the rest.
	recoverInterruptedInstall = func(context.Context) (bool, error) { return true, errors.New("daemon-reload failed") }
	platform = &fakePlatform{root: true}
	if code := RunPaperboatd(t.Context(), hookedPlatform{platform}); code != 1 || !slices.Contains(platform.calls, "restart") {
		t.Fatalf("exit %d, calls %v: a partly restored install must restart paperboatd too", code, platform.calls)
	}

	recoverInterruptedInstall = func(context.Context) (bool, error) { return false, errors.New("rename failed") }
	platform = &fakePlatform{root: true}
	if code := RunPaperboatd(t.Context(), hookedPlatform{platform}); code != paperboatdExitConfig || slices.Contains(platform.calls, "restart") {
		t.Fatalf("exit %d, calls %v: a failed undo must not stop the start before the record", code, platform.calls)
	}
}
