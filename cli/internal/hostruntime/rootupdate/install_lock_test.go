package rootupdate

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Main 15fc66e584 TestExplicitUpdateWaitsForAnotherInstallsRootStep and TestSuppliedUpdateCommitSaysWhatItWaitsForAndIsBounded
// (hostinstall/supplied_lock_unix_test.go:52,91). The updater and pb install both replaced pb: the updater now takes
// the install lock pb install and pb uninstall hold. Held, it says once what it waits for, waits at most
// installLockWait and then refuses with installlock.ErrBusy before staging anything; let go of meanwhile, the update
// goes on, and releases the lock when it ends. Mutation that fails it: install without lockInstall (the update goes
// on to ErrNoRestart while the lock is held), or lockInstall without installLockWait (the first call never returns).
func TestAnUpdateWaitsForAnInstallAndIsBounded(t *testing.T) {
	root := t.TempDir()
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(root, "state"), filepath.Join(root, "run")))
	release, err := installlock.Try()
	if errors.Is(err, os.ErrPermission) {
		t.Skip("this account may not create the install lock (Windows: a Global object needs an elevated process)")
	}
	if err != nil {
		t.Fatal(err)
	}
	previousWait := installLockWait
	t.Cleanup(func() { installLockWait = previousWait })
	installLockWait = 100 * time.Millisecond
	var log bytes.Buffer
	u := &Updater{deps: Deps{Version: "2026.12.10.1", Log: slog.New(slog.NewTextHandler(&log, nil)), Now: time.Now}}
	prepared := 0
	prepare := func(string) (candidate, error) { prepared++; return candidate{}, errors.New("staged nothing") }

	start := time.Now()
	if _, err := u.install(t.Context(), "", nil, prepare); !errors.Is(err, installlock.ErrBusy) || prepared != 0 {
		t.Fatalf("an update while an install holds the lock = %v (prepared %d), want installlock.ErrBusy", err, prepared)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("the wait was not bounded: %v", elapsed)
	}
	if got := log.String(); strings.Count(got, "waiting for another Paperboat install or uninstall that is finishing") != 1 || !strings.Contains(got, "at_most=100ms") {
		t.Fatalf("the update logged %q", got)
	}

	installLockWait = time.Minute
	time.AfterFunc(100*time.Millisecond, func() { _ = release() })
	if _, err := u.install(t.Context(), "", nil, prepare); errors.Is(err, installlock.ErrBusy) {
		t.Fatalf("an update whose install finished meanwhile = %v", err)
	}
	again, err := installlock.Try()
	if err != nil {
		t.Fatalf("the update did not release the install lock: %v", err)
	}
	_ = again()
}
