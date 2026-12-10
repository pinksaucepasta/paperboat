//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

// replaceExternally puts content at path the way another installer or the owner would: a new file renamed over it.
func replaceExternally(t *testing.T, path, content string) {
	t.Helper()
	staged := path + ".foreign"
	if err := os.WriteFile(staged, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staged, path); err != nil {
		t.Fatal(err)
	}
}

func asideOf(path string) string {
	return filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".pb-install-previous")
}

func newerBinary(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pb-newer")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho newer\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// Restored from main 15fc66e584 machineguard TestGuardInstallationRollbackPreservesExternalReplacement, on the one
// installer left (the guard runs inside paperboatd): a failed reinstall's undo leaves a file something else put in
// place meanwhile, keeps the prior copy for recovery and still starts the installed service again.
func TestFailedInstallLeavesAnExternallyReplacedFileAndStartsTheService(t *testing.T) {
	h, commands := testHost(t, "linux")
	request := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}}
	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	replaced := false
	h.ready = func(context.Context) error {
		if !replaced {
			replaced = true
			replaceExternally(t, h.binary, "foreign")
		}
		return errors.New("not ready")
	}
	h.readyWait = 300 * time.Millisecond
	*commands = nil
	err := h.install(context.Background(), ServiceRequest{Executable: newerBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "2"}}, loginAccount, nil)
	if err == nil || !strings.Contains(err.Error(), "changed by something else") {
		t.Fatalf("install err = %v, want the external change reported", err)
	}
	if data, err := os.ReadFile(h.binary); err != nil || string(data) != "foreign" {
		t.Fatalf("the externally replaced binary was changed by the undo: %q %v", data, err)
	}
	if data, err := os.ReadFile(asideOf(h.binary)); err != nil || !strings.Contains(string(data), "echo new\n") {
		t.Fatalf("the prior binary was not kept for recovery: %q %v", data, err)
	}
	if last := (*commands)[len(*commands)-1]; last != "systemctl restart paperboatd.service" {
		t.Fatalf("the installed service was not started again: %q", *commands)
	}

	// A first install's undo removes only the file it wrote, never one put there since.
	h, _ = testHost(t, "linux")
	replaced = false
	h.ready = func(context.Context) error {
		if !replaced {
			replaced = true
			replaceExternally(t, h.unitPath, "[Service]\nExecStart=/opt/other\n")
		}
		return errors.New("not ready")
	}
	h.readyWait = 300 * time.Millisecond
	if err := h.install(context.Background(), request, loginAccount, nil); err == nil || !strings.Contains(err.Error(), "changed by something else") {
		t.Fatalf("first install err = %v, want the external change reported", err)
	}
	if data, err := os.ReadFile(h.unitPath); err != nil || !strings.Contains(string(data), "/opt/other") {
		t.Fatalf("the externally written unit was removed by the undo: %q %v", data, err)
	}
}

// Restored from main 15fc66e584 machineguard TestUndoRestoreStartsTheGuardAndReportsEveryFailure: an undo whose file
// cannot be put back still starts the previous service, and the error keeps both the external change and the
// restart's own failure.
func TestFailedUndoStartsThePreviousServiceAndReportsEveryFailure(t *testing.T) {
	h, _ := testHost(t, "linux")
	request := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}}
	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	candidateFailed, restartFailed := errors.New("candidate did not start"), errors.New("previous service did not start")
	restarts := 0
	run := h.run
	h.run = func(ctx context.Context, name string, args ...string) error {
		if strings.Join(args, " ") != "restart paperboatd.service" {
			return run(ctx, name, args...)
		}
		restarts++
		if restarts == 1 {
			replaceExternally(t, h.binary, "another installer's pb")
			return candidateFailed
		}
		return restartFailed
	}
	err := h.install(context.Background(), ServiceRequest{Executable: newerBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "2"}}, loginAccount, nil)
	if restarts != 2 {
		t.Fatalf("restarts = %d, want the candidate and then the previous service", restarts)
	}
	if !errors.Is(err, candidateFailed) || !errors.Is(err, restartFailed) || !strings.Contains(err.Error(), "changed by something else") {
		t.Fatalf("err = %v, want the candidate failure, the external change and the restart failure", err)
	}
	if data, _ := os.ReadFile(h.binary); string(data) != "another installer's pb" {
		t.Fatalf("the externally replaced binary was changed: %q", data)
	}
}

// Restored from main 15fc66e584 machineguard TestGuardUnitRejectsForeignFile (its symlink half): the installer never
// writes through a link at a path it owns, and leaves the link and its target alone. The foreign-content half is
// gone by design: paperboatd's unit has a fixed name the installer owns, and a reinstall replaces it as tailscaled's
// installer replaces its launchd plist (~/ref/tailscale/cmd/tailscaled/install_darwin.go:134).
func TestReplaceFileRefusesALinkAtThePath(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "elsewhere.service")
	if err := os.WriteFile(target, []byte("[Service]\nExecStart=/bin/true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "paperboatd.service")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	wrote := false
	if _, err := replaceFile(path, func(string) error { wrote = true; return nil }); err == nil || wrote {
		t.Fatalf("replaceFile over a link: err=%v wrote=%v", err, wrote)
	}
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v %v", info, err)
	}
	if data, _ := os.ReadFile(target); string(data) != "[Service]\nExecStart=/bin/true\n" {
		t.Fatalf("the link's target changed: %q", data)
	}
	if _, err := os.Lstat(asideOf(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a previous copy was made of a link: %v", err)
	}
}
