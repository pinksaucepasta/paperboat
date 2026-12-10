//go:build linux || darwin

package hostinstall

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Restored from main 15fc66e584 TestInterruptedInstallIsRecoveredOnceAndTheUpdaterReadsTheInstalledSource
// (recover_interrupted_unix_test.go:75), ported to the one-service tip. The journal-based
// recoverInterruptedInstall was deleted in 7e7743aea6 (recover_interrupted_unix.go, 223 lines, removed with the
// multi-unit machinery); a SIGKILLed install has no automatic rollback (writer G4's note), because the in-process
// undo in install() (paperboatd_unix.go:287) never runs. What survives is recovery by the next install: each file
// replaceFile (paperboatd_unix.go:522) puts keeps the previous file hard-linked aside, removes any stale
// aside (paperboatd_unix.go:532), and finishReplace (paperboatd_unix.go:423,559) drops the asides on success. A
// later install carrying the previous source therefore overwrites the killed attempt's candidate files, clears
// their stale asides, and the install record reads the installed (previous) source again, exactly once.
func TestInterruptedInstallIsRecoveredOnceAndTheUpdaterReadsTheInstalledSource(t *testing.T) {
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
	// The killed candidate install: binary, record and unit already replaced, their previous files still
	// hard-linked aside, and SIGKILL before finishReplace or any undo could run.
	candidate := []byte("#!/bin/sh\necho candidate\n")
	simulateKilledInstall(t, h, candidate, "2")
	if record, err := h.readInstall(); err != nil || record.Version != "2" {
		t.Fatalf("fixture: the killed install's record does not read as the candidate: %+v %v", record, err)
	}
	// Recovery is the next install, carrying the previous source.
	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatalf("the install after a killed install: %v", err)
	}
	if body, err := os.ReadFile(h.binary); err != nil || string(body) != string(previousImage) {
		t.Fatalf("the binary is not back to the previous source: %q %v", body, err)
	}
	if record, err := h.readInstall(); err != nil || record.Version != "1" || record.LoginUser != "alice" {
		t.Fatalf("the installed source after recovery: %+v %v", record, err)
	}
	if body, err := os.ReadFile(h.unitPath); err != nil || string(body) != string(h.unitText()) {
		t.Fatalf("the unit is not the installed one: %q %v", body, err)
	}
	assertNoInstallAsides(t, h)
	// Once: a further identical install succeeds and changes nothing, and no aside reappears.
	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatalf("the install after the recovery: %v", err)
	}
	if body, err := os.ReadFile(h.binary); err != nil || string(body) != string(previousImage) {
		t.Fatalf("the binary changed on the second recovery install: %q %v", body, err)
	}
	if record, err := h.readInstall(); err != nil || record.Version != "1" {
		t.Fatalf("the installed source after the second install: %+v %v", record, err)
	}
	assertNoInstallAsides(t, h)
}

// asideOf is replaceFile's kept-previous copy of path (paperboatd_unix.go:531).
func asideOf(path string) string {
	return filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".pb-install-previous")
}

// simulateKilledInstall lays out exactly what a SIGKILLed install leaves behind: for the binary, the install
// record and the unit, the previous file hard-linked aside (or, on a first install, a stale aside) and the
// candidate already in place. No undo runs: that is the point of the fixture.
func simulateKilledInstall(t *testing.T, h unixHost, candidate []byte, version string) {
	t.Helper()
	record, err := json.MarshalIndent(statedir.Install{LoginUser: "alice", UID: 1000, GID: 1000, Home: "/home/alice", ControlURL: "https://pprbt.example", Version: version, Installed: h.now().UTC()}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string][]byte{
		h.binary:               candidate,
		statedir.InstallFile(): record,
		h.unitPath:             []byte("candidate unit\n"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(path); err == nil {
			if err := os.Link(path, asideOf(path)); err != nil {
				t.Fatalf("keeping the previous %s aside: %v", path, err)
			}
		} else if err := os.WriteFile(asideOf(path), []byte("stale aside\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(statedir.Base(), 0o755); err != nil {
		t.Fatal(err)
	}
}

func assertNoInstallAsides(t *testing.T, h unixHost) {
	t.Helper()
	for path := range map[string]bool{h.binary: true, h.unitPath: true, statedir.InstallFile(): true} {
		if _, err := os.Lstat(asideOf(path)); !os.IsNotExist(err) {
			t.Fatalf("the kept-previous copy of %s survived: %v", path, err)
		}
	}
	for _, dir := range []string{filepath.Dir(h.binary), filepath.Dir(h.unitPath), statedir.Base()} {
		_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && strings.HasSuffix(entry.Name(), ".pb-install-previous") {
				t.Errorf("install debris %s left behind", path)
			}
			return nil
		})
	}
}
