package inbox

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeFile(t *testing.T, root, name, content string, modified time.Time) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
}

func TestFilesListsDeliveredFilesNewestFirstAndFindsByID(t *testing.T) {
	root := t.TempDir()
	base := time.Date(2026, 10, 18, 9, 0, 0, 0, time.UTC)
	writeFile(t, root, "old.txt", "old", base)
	writeFile(t, root, "new.txt", "newer", base.Add(time.Hour))
	writeFile(t, root, ".paperboat-receipts.json", "{}", base.Add(2*time.Hour))
	writeFile(t, root, ".paperboat-transfer-self_0123456789abcdef.part", "partial", base.Add(2*time.Hour))
	if err := os.Mkdir(filepath.Join(root, "folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "folder/inside.txt", "x", base)
	writeFile(t, root, "folder/.hidden", "x", base)
	if err := os.Symlink(filepath.Join(root, "old.txt"), filepath.Join(root, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(root, "folder"), base, base.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	files, total, err := Entries(root, 0, 10)
	if err != nil || total != 3 || len(files) != 3 || files[0].Name != "folder" || !files[0].Folder || files[0].Items != 2 || files[1].Name != "new.txt" || files[1].Size != 5 || files[2].Name != "old.txt" {
		t.Fatalf("files = %+v err=%v", files, err)
	}
	if files, total, err := Entries(root, 0, 1); err != nil || total != 3 || len(files) != 1 {
		t.Fatalf("limited to one: %+v of %d, %v", files, total, err)
	}
	found, err := Find(root, idIn(root, "old.txt"))
	if err != nil || found.Name != "old.txt" {
		t.Fatalf("find = %+v err=%v", found, err)
	}
	for _, id := range []string{idIn(root, "link.txt"), idIn(root, ".paperboat-receipts.json"), "", "../etc/passwd", "ABCDEF0123456789", "short"} {
		if _, err := Find(root, id); !errors.Is(err, ErrFileNotFound) {
			t.Errorf("id %q: %v", id, err)
		}
	}
}

// A browser reads the Inbox on from where the machine's page ended: every file past the first 200 is listed once.
func TestEntriesGoOnFromAnOffset(t *testing.T) {
	root := t.TempDir()
	base := time.Date(2026, 10, 18, 9, 0, 0, 0, time.UTC)
	for i := range 201 {
		writeFile(t, root, fmt.Sprintf("f%03d", i), "x", base.Add(time.Duration(i)*time.Second))
	}
	if files, total, err := Entries(root, 200, 200); err != nil || total != 201 || len(files) != 1 || files[0].Name != "f000" {
		t.Fatalf("from 200: %+v of %d, %v", files, total, err)
	}
	if files, total, err := Entries(root, 500, 200); err != nil || total != 201 || len(files) != 0 {
		t.Fatalf("past the end: %d of %d, %v", len(files), total, err)
	}
}

func TestOpenReadsOnlyDeliveredRegularFiles(t *testing.T) {
	root := t.TempDir()
	base := time.Date(2026, 10, 18, 9, 0, 0, 0, time.UTC)
	writeFile(t, root, "a.txt", "hello", base)
	handle, file, err := Open(root, idIn(root, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	buffer := make([]byte, 16)
	n, _ := handle.Read(buffer)
	if string(buffer[:n]) != "hello" || file.Size != 5 || file.Name != "a.txt" {
		t.Fatalf("read %q file=%+v", buffer[:n], file)
	}
	// Replaced by a link after the listing: refused, never followed. Windows cannot delete a file
	// that is still open, so the handle is released first.
	if err := handle.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "a.txt")); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "a.txt")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Open(root, idIn(root, "a.txt")); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("link followed: %v", err)
	}
}

func TestRemoveDeletesOneFileAndKeepsTheRest(t *testing.T) {
	root := t.TempDir()
	base := time.Date(2026, 10, 18, 9, 0, 0, 0, time.UTC)
	writeFile(t, root, "a.txt", "a", base)
	writeFile(t, root, "b.txt", "b", base)
	writeFile(t, root, ".paperboat-receipts.json", "{}", base)
	if err := Remove(root, idIn(root, "a.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "a.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a.txt still there: %v", err)
	}
	for _, name := range []string{"b.txt", ".paperboat-receipts.json"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatalf("%s removed: %v", name, err)
		}
	}
	if err := Remove(root, idIn(root, "a.txt")); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("second remove: %v", err)
	}
	if err := Remove(root, idIn(root, ".paperboat-receipts.json")); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("the journal is removable: %v", err)
	}
}

func folderFixture(t *testing.T) (root, id string) {
	t.Helper()
	root = t.TempDir()
	base := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	for _, dir := range []string{"project/src/deep", "project/.git"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, root, "project/readme.md", "read me", base)
	writeFile(t, root, "project/src/main.go", "package main", base)
	writeFile(t, root, "project/.git/config", "secret", base)
	writeFile(t, root, "beside.txt", "beside", base)
	return root, idIn(root, "project")
}

func TestFolderEntriesListsOneLevelAndOpensNestedFiles(t *testing.T) {
	root, id := folderFixture(t)
	folder, entry, err := OpenFolder(root, id)
	if err != nil || entry.Name != "project" {
		t.Fatalf("%+v, %v", entry, err)
	}
	defer folder.Close()
	files, total, err := FolderEntries(folder, "", 10)
	if err != nil || total != 3 || files[0].Name != ".git" || files[1].Name != "src" || !files[1].Folder || files[2].Name != "readme.md" || files[2].Size != 7 {
		t.Fatalf("top = %+v of %d, %v", files, total, err)
	}
	if files, total, err = FolderEntries(folder, "src", 1); err != nil || total != 2 || len(files) != 1 || files[0].Name != "deep" {
		t.Fatalf("src = %+v of %d, %v", files, total, err)
	}
	handle, file, err := OpenInFolder(folder, "src/main.go")
	if err != nil || file.Name != "main.go" {
		t.Fatalf("%+v, %v", file, err)
	}
	defer handle.Close()
	if body, _ := io.ReadAll(handle); !bytes.Equal(body, []byte("package main")) {
		t.Fatalf("body = %q", body)
	}
	if size, err := Size(root, id); err != nil || size != int64(len("read me")+len("package main")+len("secret")) {
		t.Fatalf("size = %d, %v", size, err)
	}
	if _, _, err := Open(root, id); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("a folder opened as a file: %v", err)
	}
	if _, _, err := OpenFolder(root, idIn(root, "beside.txt")); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("a file opened as a folder: %v", err)
	}
}

func TestNothingOutsideADeliveredFolderIsReached(t *testing.T) {
	root, id := folderFixture(t)
	outside := t.TempDir()
	writeFile(t, outside, "secret.txt", "secret", time.Now())
	paths := []string{"..", "../beside.txt", "src/../../beside.txt", "/etc/passwd", filepath.Join(outside, "secret.txt"), "./readme.md", "src//main.go", "readme.md\x00"}
	folder, _, err := OpenFolder(root, id)
	if err != nil {
		t.Fatal(err)
	}
	defer folder.Close()
	if err := os.Symlink(outside, filepath.Join(root, "project", "out")); err != nil {
		t.Logf("no links here: %v", err)
	} else {
		paths = append(paths, "out", "out/secret.txt")
		// Listed as a folder, then swapped for a link: the listing is no permission.
		if files, _, err := FolderEntries(folder, "src", 10); err != nil || len(files) != 2 {
			t.Fatalf("src = %+v, %v", files, err)
		}
		if err := os.RemoveAll(filepath.Join(root, "project", "src")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(root, "project", "src")); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, "src", "src/secret.txt")
	}
	for _, path := range paths {
		if handle, _, err := OpenInFolder(folder, path); !errors.Is(err, ErrFileNotFound) {
			if handle != nil {
				handle.Close()
			}
			t.Errorf("OpenInFolder(%q): %v", path, err)
		}
		if _, _, err := FolderEntries(folder, path, 10); !errors.Is(err, ErrFileNotFound) {
			t.Errorf("FolderEntries(%q): %v", path, err)
		}
	}
}

func TestRemoveDeletesAFolderButNothingItsLinksPointTo(t *testing.T) {
	root, id := folderFixture(t)
	outside := t.TempDir()
	writeFile(t, outside, "keep.txt", "keep", time.Now())
	if err := os.Symlink(outside, filepath.Join(root, "project", "out")); err != nil {
		t.Logf("no links here: %v", err)
	}
	if err := Remove(root, id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, "project")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the folder is still there: %v", err)
	}
	for _, path := range []string{filepath.Join(outside, "keep.txt"), filepath.Join(root, "beside.txt")} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("deleted too: %v", err)
		}
	}
	// A link that has the folder's name is not the folder.
	if err := os.Symlink(outside, filepath.Join(root, "project")); err == nil {
		if err := Remove(root, id); !errors.Is(err, ErrFileNotFound) {
			t.Fatalf("a link was removed as the folder: %v", err)
		}
		if _, _, err := OpenFolder(root, id); !errors.Is(err, ErrFileNotFound) {
			t.Fatalf("a link was opened as the folder: %v", err)
		}
	}
}
