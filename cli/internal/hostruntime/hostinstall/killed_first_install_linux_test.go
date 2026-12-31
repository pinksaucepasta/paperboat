//go:build linux

package hostinstall

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// A killed first install leaves candidate files (binary, record, unit), stale kept copies and the
// state directory. The next install is the recovery: it removes the stale copies, overwrites the
// files and leaves no debris.
func TestKilledFirstEnrollmentLeavesNoCandidateSessionOwnerOrPin(t *testing.T) {
	h, _ := testHost(t, "linux")
	source := sourceBinary(t)
	previousImage, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	// A first install killed after it had copied its candidate in: candidate binary, record and unit present,
	// stale asides beside them, no previous installation anywhere.
	candidate := []byte("#!/bin/sh\necho candidate\n")
	simulateKilledInstall(t, h, candidate, "2")
	if record, err := h.readInstall(); err != nil || record.Version != "2" {
		t.Fatalf("fixture: the killed first install's record does not read as the candidate: %+v %v", record, err)
	}

	// The retry is the first successful install; nothing of the killed candidate survives it.
	request := ServiceRequest{Executable: source, ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}}
	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatalf("the install after a killed first install: %v", err)
	}
	if body, err := os.ReadFile(h.binary); err != nil || string(body) != string(previousImage) {
		t.Fatalf("the candidate binary survived the retry: %q %v", body, err)
	}
	if record, err := h.readInstall(); err != nil || record.Version != "1" {
		t.Fatalf("the candidate record survived the retry: %+v %v", record, err)
	}
	if body, err := os.ReadFile(h.unitPath); err != nil || string(body) != string(h.unitText()) {
		t.Fatalf("the candidate unit survived the retry: %q %v", body, err)
	}
	assertNoInstallAsides(t, h)
	// No candidate session owner or pin: the installer stages neither, on the retry or the killed attempt.
	for _, dir := range []string{statedir.Base(), filepath.Dir(h.binary), filepath.Dir(h.unitPath)} {
		_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && (strings.Contains(entry.Name(), "session-owner") || strings.Contains(entry.Name(), "sessionowner") || entry.Name() == "pins") {
				t.Errorf("candidate session-owner/pin artifact %s left by the installer", path)
			}
			return nil
		})
	}
}
