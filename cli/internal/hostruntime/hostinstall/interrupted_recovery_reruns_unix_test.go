//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Restored from main 15fc66e584 TestInterruptedRecoveryRunsAgainFromTheTop
// (recover_interrupted_unix_test.go:129), ported to the one-service tip. The journal-based recovery was deleted
// in 7e7743aea6 (recover_interrupted_unix.go); a SIGKILLed install has no automatic rollback (writer G4's note).
// The tip's retry-from-the-top state is the set of files a killed install left (candidate binary, record and
// unit, previous files hard-linked aside by replaceFile, paperboatd_unix.go:522): a recovery install that fails
// midway undoes itself in install()'s defer (paperboatd_unix.go:287), renaming every aside back over its path
// before starting the previous service (paperboatd_unix.go:546), so the killed attempt's files are exactly
// restored and a later install reruns the whole overwrite from the top. Once that install completes,
// finishReplace (paperboatd_unix.go:423,559) has dropped the asides and a further install changes nothing.
func TestInterruptedRecoveryRunsAgainFromTheTop(t *testing.T) {
	h, _ := testHost(t, "linux")
	source := sourceBinary(t)
	previousImage, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	request := ServiceRequest{Executable: source, ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}}
	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	candidate := []byte("#!/bin/sh\necho candidate\n")
	simulateKilledInstall(t, h, candidate, "2")

	// The recovery install is itself interrupted: the service never becomes ready, so it undoes itself.
	h.readyWait = 150 * time.Millisecond
	h.ready = func(context.Context) error { return errors.New("not ready") }
	if err := h.install(context.Background(), request, loginAccount, nil); err == nil {
		t.Fatal("the interrupted recovery install succeeded")
	}
	// Its undo restored the killed attempt's files whole - the state a rerun starts from - not a half-overwritten mix.
	if body, err := os.ReadFile(h.binary); err != nil || string(body) != string(candidate) {
		t.Fatalf("the interrupted recovery left the binary half-restored: %q %v", body, err)
	}
	if record, err := h.readInstall(); err != nil || record.Version != "2" {
		t.Fatalf("the interrupted recovery left the record half-restored: %+v %v", record, err)
	}
	if body, err := os.ReadFile(h.unitPath); err != nil || string(body) != "candidate unit\n" {
		t.Fatalf("the interrupted recovery left the unit half-restored: %q %v", body, err)
	}
	assertNoInstallAsides(t, h)
	if _, err := os.Lstat(statedir.InstallFile()); err != nil {
		t.Fatalf("the install record vanished in the interrupted recovery: %v", err)
	}

	// Rerun from the top: the whole install happens again and completes on the previous source.
	h.ready = func(context.Context) error { return nil }
	h.readyWait = time.Second
	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatalf("the rerun recovery install: %v", err)
	}
	if body, err := os.ReadFile(h.binary); err != nil || string(body) != string(previousImage) {
		t.Fatalf("the rerun did not put the previous binary back: %q %v", body, err)
	}
	if record, err := h.readInstall(); err != nil || record.Version != "1" {
		t.Fatalf("the rerun did not put the previous record back: %+v %v", record, err)
	}
	if body, err := os.ReadFile(h.unitPath); err != nil || string(body) != string(h.unitText()) {
		t.Fatalf("the rerun did not put the installed unit back: %q %v", body, err)
	}
	assertNoInstallAsides(t, h)

	// A finished recovery never reruns: one more identical install leaves every file byte-identical.
	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatalf("the install after the finished recovery: %v", err)
	}
	if body, err := os.ReadFile(h.binary); err != nil || string(body) != string(previousImage) {
		t.Fatalf("the finished recovery was rerun (binary): %q %v", body, err)
	}
	if record, err := h.readInstall(); err != nil || record.Version != "1" {
		t.Fatalf("the finished recovery was rerun (record): %+v %v", record, err)
	}
	assertNoInstallAsides(t, h)
}
