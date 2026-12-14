//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

func useHost(t *testing.T, h unixHost) {
	t.Helper()
	previous := newUnixHost
	t.Cleanup(func() { newUnixHost = previous })
	newUnixHost = func() unixHost { return h }
}

func markPending(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(installPendingFile(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A reinstall killed after it replaced the binary, the record and the unit is undone at paperboatd's next start
// (old RecoverInterrupted, 5de27f71b6 recover_interrupted_unix.go:37), once: the previous files are back and no
// kept copy or mark is left.
func TestKilledReinstallIsUndoneAtTheNextStart(t *testing.T) {
	h, _ := testHost(t, "linux")
	useHost(t, h)
	source := sourceBinary(t)
	previousImage, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.install(context.Background(), ServiceRequest{Executable: source, ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}}, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	if exists(installPendingFile()) {
		t.Fatal("a committed install left its pending mark")
	}
	simulateKilledInstall(t, h, []byte("#!/bin/sh\necho candidate\n"), "2")
	markPending(t)

	restored, err := RecoverInterrupted(context.Background())
	if err != nil || !restored {
		t.Fatalf("recovery: restored %v, %v", restored, err)
	}
	if body, err := os.ReadFile(h.binary); err != nil || string(body) != string(previousImage) {
		t.Fatalf("the binary is not the previous one: %q %v", body, err)
	}
	if record, err := h.readInstall(); err != nil || record.Version != "1" {
		t.Fatalf("the record is not the previous one: %+v %v", record, err)
	}
	if body, err := os.ReadFile(h.unitPath); err != nil || string(body) != string(h.unitText()) {
		t.Fatalf("the unit is not the previous one: %q %v", body, err)
	}
	assertNoInstallAsides(t, h)
	if exists(installPendingFile()) {
		t.Fatal("the pending mark survived a finished recovery")
	}
	if restored, err := RecoverInterrupted(context.Background()); err != nil || restored {
		t.Fatalf("a second start recovered again: %v %v", restored, err)
	}
}

// A running install holds the lock: its pending mark and kept copies are its own, never restored under it.
func TestRecoveryLeavesARunningInstallAlone(t *testing.T) {
	h, _ := testHost(t, "linux")
	useHost(t, h)
	if err := h.install(context.Background(), ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}}, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	simulateKilledInstall(t, h, []byte("candidate"), "2")
	markPending(t)
	release, err := installlock.Try()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = release() }()
	if restored, err := RecoverInterrupted(context.Background()); err != nil || restored {
		t.Fatalf("recovered under a running install: %v %v", restored, err)
	}
	if body, _ := os.ReadFile(h.binary); string(body) != "candidate" || !exists(installPendingFile()) {
		t.Fatalf("the running install's files were changed: binary %q", body)
	}
}

// A killed first install kept no previous copies: what it installed stays (nothing to go back to), and the mark goes.
func TestKilledFirstInstallIsKept(t *testing.T) {
	h, _ := testHost(t, "linux")
	useHost(t, h)
	for path, body := range map[string]string{h.binary: "candidate", h.unitPath: "unit"} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	markPending(t)
	if restored, err := RecoverInterrupted(context.Background()); err != nil || restored {
		t.Fatalf("a first install was undone: %v %v", restored, err)
	}
	if body, _ := os.ReadFile(h.binary); string(body) != "candidate" || exists(installPendingFile()) {
		t.Fatalf("binary %q, mark kept %v", body, exists(installPendingFile()))
	}
}

// A failed install undoes itself and leaves no mark either: recovery has nothing to put back over its result.
func TestFailedInstallLeavesNoPendingMark(t *testing.T) {
	h, _ := testHost(t, "linux")
	request := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}}
	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	h.ready, h.readyWait = func(context.Context) error { return errors.New("not ready") }, 300*time.Millisecond
	request.Source.Version = "2"
	if err := h.install(context.Background(), request, loginAccount, nil); err == nil {
		t.Fatal("an install whose service never got ready succeeded")
	}
	if exists(installPendingFile()) {
		t.Fatal("a failed install left its pending mark")
	}
}
