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

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics/diagnosticstest"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// The updater takes the install lock pb install and pb uninstall hold. While held it says once what it
// waits for, waits at most installLockWait, then refuses with installlock.ErrBusy before staging; if
// released meanwhile, the update goes on.
func TestAnUpdateWaitsForAnInstallAndIsBounded(t *testing.T) {
	root := t.TempDir()
	t.Setenv(localtestroot.EnvName, filepath.Clean(root))
	release, err := installlock.Try() // TestMain's file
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

// The start-time rollback (EarlyStart, ConfirmOrRollback) writes pb.previous over pb, which a pb install holding the
// install lock may be replacing at that moment; and that install waits for this very start to report ready. So the
// rollback takes the lock without waiting: held, it changes nothing and leaves pending.json for the next start.
// Mutation that fails it: rollback without installlock.Try (it goes on to restore pb.previous over the binary).
func TestARollbackDuringAnInstallChangesNothingAndDoesNotWait(t *testing.T) {
	root := t.TempDir()
	t.Setenv(localtestroot.EnvName, filepath.Clean(root))
	binary := filepath.Join(root, "pb")
	if err := os.WriteFile(binary, []byte("installed by pb install"), 0o755); err != nil {
		t.Fatal(err)
	}
	release, err := installlock.Try() // TestMain's file
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	u := &Updater{deps: Deps{Version: "2026.12.10.1", Log: slog.New(slog.DiscardHandler), Now: time.Now}}
	start := time.Now()
	err = u.rollback(t.Context(), binary, Pending{From: "2026.12.9.1", To: "2026.12.10.1", Source: sourceSupplied}, "not ready", "never_ready", true)
	if !errors.Is(err, installlock.ErrBusy) || time.Since(start) > time.Second {
		t.Fatalf("a rollback while an install holds the lock = %v after %v, want installlock.ErrBusy at once", err, time.Since(start))
	}
	if data, _ := os.ReadFile(binary); string(data) != "installed by pb install" {
		t.Fatalf("the rollback changed the installed binary: %q", data)
	}
}

func TestARefusedUpdateRollbackIsInTheBundle(t *testing.T) {
	root := t.TempDir()
	t.Setenv(localtestroot.EnvName, filepath.Clean(root))
	events := diagnosticstest.Capture(t)
	release, err := installlock.Try() // TestMain's file
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	u := &Updater{deps: Deps{Version: "2026.12.10.1", Log: slog.Default(), Now: time.Now}}
	err = u.rollback(t.Context(), filepath.Join(root, "pb"), Pending{From: "2026.12.9.1", To: "2026.12.10.1", Source: sourceSupplied}, "not ready", "never_ready", true)
	if !errors.Is(err, installlock.ErrBusy) {
		t.Fatalf("rollback = %v", err)
	}
	diagnosticstest.Wants(t, events(), `"message":`, `update failed`, `"stage":"never_ready"`, `"cause":`)
}
