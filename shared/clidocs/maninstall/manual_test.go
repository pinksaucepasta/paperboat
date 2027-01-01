package maninstall

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"testing/fstest"
)

// testSet carries enough pages that a refresh of all of them is a batch.
func testSet(program string) Set {
	pages := fstest.MapFS{"man/man1/" + program + ".1": {Data: []byte("root page")}}
	for i := range 120 {
		pages[fmt.Sprintf("man/man1/%s-%03d.1", program, i)] = &fstest.MapFile{Data: []byte("page")}
	}
	return Set{Program: program, Pages: pages}
}

var (
	pb      = testSet("pb")
	Install = pb.Install
	Remove  = pb.Remove
)

// Both programs write into the same man directory: neither touches the other's pages.
func TestManualSetsLeaveEachOthersPages(t *testing.T) {
	dir, pbh := t.TempDir(), testSet("pbh")
	if err := errors.Join(Install(dir), pbh.Install(dir), Remove(dir)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "man1", "pbh-000.1")); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(Install(dir), pbh.Remove(dir)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "man1", "pb-000.1")); err != nil {
		t.Fatal(err)
	}
}

func TestManualInstallRepairAndRemovePreservesUnownedFiles(t *testing.T) {
	dir := t.TempDir()
	if err := Install(dir); err != nil {
		t.Fatal(err)
	}
	page := filepath.Join(dir, "man1", "pb.1")
	want, err := os.ReadFile(page)
	if err != nil || !bytes.HasPrefix(want, []byte(manualMarker)) {
		t.Fatalf("page: %v", err)
	}
	for name, data := range map[string]string{"other.1": "unrelated", "pb-personal.1": "user-owned", "pb-removed.1": manualMarker + "old page"} {
		if err := os.WriteFile(filepath.Join(dir, "man1", name), []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(page, []byte("interrupted old page"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := Install(dir); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(page)
	if !bytes.Equal(got, want) {
		t.Fatal("manual was not repaired")
	}
	if _, err := os.Stat(filepath.Join(dir, "man1", "pb-removed.1")); !os.IsNotExist(err) {
		t.Fatalf("obsolete owned page: %v", err)
	}
	if err := Remove(dir); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"other.1", "pb-personal.1"} {
		if _, err := os.Stat(filepath.Join(dir, "man1", name)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(page); !os.IsNotExist(err) {
		t.Fatalf("owned page retained: %v", err)
	}
	if err := Remove(dir); err != nil {
		t.Fatal(err)
	}
}

func TestManualInstallRejectsSymlinks(t *testing.T) {
	for _, kind := range []string{"section", "page"} {
		t.Run(kind, func(t *testing.T) {
			dir, outside := t.TempDir(), t.TempDir()
			if kind == "section" {
				if err := os.Symlink(outside, filepath.Join(dir, "man1")); err != nil {
					t.Skip(err)
				}
			} else {
				if err := os.Mkdir(filepath.Join(dir, "man1"), 0755); err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(outside, "target")
				if err := os.WriteFile(target, []byte("preserve"), 0644); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, filepath.Join(dir, "man1", "pb.1")); err != nil {
					t.Skip(err)
				}
			}
			if err := Install(dir); err == nil {
				t.Fatal("accepted symlink")
			}
			if kind == "page" {
				data, _ := os.ReadFile(filepath.Join(outside, "target"))
				if string(data) != "preserve" {
					t.Fatal("modified link target")
				}
			}
		})
	}
}

func TestManualRemovalPreservesUnreadablePageAndRecovers(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses file read permissions")
	}
	if runtime.GOOS == "windows" {
		t.Skip("mode 0 only makes a Windows file read-only; it stays readable")
	}
	dir := t.TempDir()
	section := filepath.Join(dir, "man1")
	if err := os.Mkdir(section, 0o755); err != nil {
		t.Fatal(err)
	}
	page := filepath.Join(section, "pb-private-path.1")
	if err := os.WriteFile(page, []byte(manualMarker+"page"), 0); err != nil {
		t.Fatal(err)
	}
	err := Remove(dir)
	var pathErr *os.PathError
	if !errors.Is(err, os.ErrPermission) || !errors.As(err, &pathErr) || pathErr.Path != page {
		t.Fatalf("manual removal lost original permission cause: %T", err)
	}
	if _, err := os.Lstat(page); err != nil {
		t.Fatal("unreadable page was not preserved")
	}
	if err := os.Chmod(page, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Remove(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(page); !os.IsNotExist(err) {
		t.Fatal("recovered removal left owned page")
	}
}

// An installed, identical page is not rewritten: the activation helper refreshes the manual on every update under a
// 30 s deadline.
func TestManualInstallLeavesIdenticalPagesUntouched(t *testing.T) {
	dir := t.TempDir()
	if err := Install(dir); err != nil {
		t.Fatal(err)
	}
	page := filepath.Join(dir, "man1", "pb.1")
	before, err := os.Stat(page)
	if err != nil {
		t.Fatal(err)
	}
	if err := Install(dir); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(page)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("an identical page was replaced: %v", err)
	}
	if runtime.GOOS == "windows" {
		return // no POSIX modes to correct
	}
	if err := os.Chmod(page, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Install(dir); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(page); err != nil || info.Mode().Perm() != 0644 {
		t.Fatalf("a page with the wrong mode was kept: %v", err)
	}
}

// A version hop changes the pages: a refresh of every page syncs once, not per file, and leaves no temporary file.
func TestManualRefreshOfEveryPageSyncsOnce(t *testing.T) {
	var syncs int
	previous := syncFile
	syncFile = func(file *os.File) error { syncs++; return previous(file) }
	defer func() { syncFile = previous }()
	dir := t.TempDir()
	if err := Install(dir); err != nil { // every page is new
		t.Fatal(err)
	}
	if syncs != 1 {
		t.Fatalf("a first install of every page synced %d times, want 1", syncs)
	}
	section := filepath.Join(dir, "man1")
	entries, err := os.ReadDir(section)
	if err != nil || len(entries) < 100 {
		t.Fatalf("pages: %d %v", len(entries), err)
	}
	for _, entry := range entries { // a version hop: every page differs
		if err := os.WriteFile(filepath.Join(section, entry.Name()), []byte("old"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	syncs = 0
	if err := Install(dir); err != nil {
		t.Fatal(err)
	}
	if err := Install(dir); err != nil || syncs != 1 { // nothing left to write: no sync at all
		t.Fatalf("a refresh with nothing to write synced (total %d): %v", syncs, err)
	}
	after, err := os.ReadDir(section)
	if syncs != 1 || err != nil || len(after) != len(entries) {
		t.Fatalf("a refresh of every page synced %d times (want 1), %d files (want %d): %v", syncs, len(after), len(entries), err)
	}
	if body, err := os.ReadFile(filepath.Join(section, "pb.1")); err != nil || !bytes.HasPrefix(body, []byte(manualMarker)) {
		t.Fatalf("page not refreshed: %v", err)
	}
}
