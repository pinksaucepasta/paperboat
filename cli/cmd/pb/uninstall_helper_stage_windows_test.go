//go:build windows

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// pb uninstall of the installed pb.exe: the system runtime step removes C:\Program Files\Paperboat, the folder that
// pb.exe runs from, and the product step then copied the cleanup helper from that gone path ("Could not remove
// ...\bin\pb.exe: The system cannot find the path specified", G-13 12-14). The helper is copied before any step, so
// it outlives the folder, and nothing of Program Files\Paperboat is left; a copy that fails says so in its own words.
func TestUninstallHelperOutlivesTheProgramFilesFolder(t *testing.T) {
	scratch := t.TempDir()
	product := filepath.Join(scratch, "Program Files", "Paperboat")
	installed := filepath.Join(product, "bin", "pb.exe")
	if err := os.MkdirAll(filepath.Dir(installed), 0o700); err != nil {
		t.Fatal(err)
	}
	want := []byte("installed pb.exe bytes")
	if err := os.WriteFile(installed, want, 0o700); err != nil {
		t.Fatal(err)
	}
	executable := installed
	ctx := withWindowsUninstallDependencies(t.Context(), func(d *windowsUninstallDependencies) {
		d.executable = func() (string, error) { return executable, nil }
		d.root = func() string { return filepath.Join(scratch, "Paperboat Uninstall") }
	})
	helper := stagePlatformUninstallHelper(ctx)
	if helper.err != nil {
		t.Fatalf("staging the helper: %v", helper.err)
	}
	if err := os.RemoveAll(product); err != nil { // the system runtime step
		t.Fatal(err)
	}
	if _, err := os.Lstat(product); !os.IsNotExist(err) {
		t.Fatalf("Program Files\\Paperboat is left: %v", err)
	}
	if got, err := os.ReadFile(helper.path); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("the helper after the product folder went: %q, %v", got, err)
	}
	helper.discardUnlessLaunched()
	if _, err := os.Lstat(helper.directory); !os.IsNotExist(err) {
		t.Fatalf("an unlaunched helper's copy stays: %v", err)
	}

	executable = installed // gone now
	failed := stagePlatformUninstallHelper(ctx)
	detail := purgeIncompleteDetail(uninstallCleanupError{err: failed.err})
	if failed.err == nil || !strings.Contains(detail, "Could not copy pb.exe for the cleanup helper") || strings.Contains(detail, "Could not remove") {
		t.Fatalf("a helper copy that failed says %q (%v)", detail, failed.err)
	}
	if failed.directory != "" {
		if _, err := os.Lstat(failed.directory); !os.IsNotExist(err) {
			t.Fatalf("a failed copy left its folder: %v", err)
		}
	}
}

// The helper's plan names only what is in the owner's profile: statedir.Base() (ProgramData\Paperboat, user\
// included) goes with the system runtime step, and the helper refuses any path outside the profile, which failed the
// whole uninstall ("a Paperboat user state path is outside the owner's profile", G-13 12-14).
func TestUninstallHelperPlanLeavesProgramDataToTheSystemStep(t *testing.T) {
	scratch := t.TempDir()
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(scratch, "ProgramData", "Paperboat"), filepath.Join(scratch, "run")))
	profile := filepath.Join(scratch, "Users", "ana", "AppData", "Local", "Paperboat")
	inBase := []string{statedir.Base(), statedir.UserDir(), filepath.Join(strings.ToUpper(statedir.UserDir()), "config")}
	got := platformUserRemovalRoots(append([]string{profile}, inBase...))
	if !slices.Equal(got, []string{profile}) {
		t.Fatalf("the helper's plan names %q", got)
	}
}
