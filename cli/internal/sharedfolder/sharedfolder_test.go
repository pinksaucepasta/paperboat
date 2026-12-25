package sharedfolder

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"
)

func write(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("content of "+filepath.Base(path)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func openRoot(t *testing.T, folder string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(folder)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func TestOpenGivesFilesAndFoldersInside(t *testing.T) {
	folder := t.TempDir()
	write(t, filepath.Join(folder, "css", "site.css"))
	file, info, err := Open(openRoot(t, folder), "css/site.css")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if body, _ := io.ReadAll(file); string(body) != "content of site.css" || !info.Mode().IsRegular() {
		t.Fatalf("body = %q, info = %v", body, info)
	}
	write(t, filepath.Join(folder, "vendors~main.js")) // not a Windows short name
	for _, name := range []string{".", "css", "vendors~main.js"} {
		file, info, err := Open(openRoot(t, folder), name)
		if err != nil || info.IsDir() == (name == "vendors~main.js") {
			t.Fatalf("Open(%q) = %v, %v", name, info, err)
		}
		file.Close()
	}
}

func TestOpenRefusesOutsideHiddenAndLinks(t *testing.T) {
	parent := t.TempDir()
	folder := filepath.Join(parent, "site")
	write(t, filepath.Join(parent, "outside.txt"))
	write(t, filepath.Join(folder, "page.txt"))
	write(t, filepath.Join(folder, ".env"))
	write(t, filepath.Join(folder, ".git", "config"))
	write(t, filepath.Join(folder, "docs", ".private", "a.txt"))
	names := []string{"", "/page.txt", "../outside.txt", "docs/../../outside.txt", "./page.txt", "page.txt/", "missing.txt", "page.txt\x00",
		".env", ".git", ".git/config", "docs/.private/a.txt", "\u200c.git/config"}
	if runtime.GOOS == "windows" {
		names = append(names, `..\outside.txt`, "GIT~1/config", "page.txt::$DATA", filepath.ToSlash(filepath.Join(parent, "outside.txt")))
	}
	for link, target := range map[string]string{"out.txt": filepath.Join(parent, "outside.txt"), "up": "..", "in.txt": "page.txt", "env.txt": ".env"} {
		if err := os.Symlink(target, filepath.Join(folder, link)); err != nil {
			if runtime.GOOS == "windows" {
				t.Logf("no links here: %v", err)
				break
			}
			t.Fatal(err)
		}
		names = append(names, link, link+"/outside.txt")
	}
	for _, name := range names {
		if file, _, err := Open(openRoot(t, folder), name); err == nil {
			file.Close()
			t.Errorf("Open(%q) opened a file that is not shared", name)
		}
	}
	if _, _, err := Open(openRoot(t, folder), ".env"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a hidden file answers %v, want not found", err)
	}
}

func TestEnterRefusesALinkPutInTheFoldersPlace(t *testing.T) {
	parent, outside := t.TempDir(), t.TempDir()
	write(t, filepath.Join(outside, "secret.txt"))
	if err := os.Symlink(outside, filepath.Join(parent, "docs")); err != nil {
		t.Skip(err)
	}
	if folder, err := Enter(openRoot(t, parent), "docs"); err == nil {
		folder.Close()
		t.Fatal("entered a link")
	}
	if file, _, err := OpenEntry(openRoot(t, parent), "docs"); err == nil {
		file.Close()
		t.Fatal("opened a link")
	}
}

// archiveFixture is a folder with nested, empty, hidden and linked entries and a name too long for a plain tar header.
func archiveFixture(t *testing.T) (folder, long string) {
	t.Helper()
	folder = filepath.Join(t.TempDir(), "proj")
	long = string(bytes.Repeat([]byte("n"), 150)) + ".txt"
	for _, name := range []string{"a.txt", "src/deep/ünï.txt", "src/" + long, ".git/config", "src/.env"} {
		write(t, filepath.Join(folder, filepath.FromSlash(name)))
	}
	if err := os.WriteFile(filepath.Join(folder, "big.bin"), bytes.Repeat([]byte("0123456789abcdef"), 9000), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(folder, "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.txt", filepath.Join(folder, "link.txt")); err != nil {
		t.Logf("no links here: %v", err)
	}
	return folder, long
}

func TestArchiveIsATarReadableInAnyPart(t *testing.T) {
	folder, long := archiveFixture(t)
	archive, err := ScanArchive(openRoot(t, folder))
	if err != nil {
		t.Fatal(err)
	}
	read := func(size int64) []byte {
		reader := archive.Reader(openRoot(t, folder))
		defer reader.Close()
		out := make([]byte, 0, archive.Size)
		for offset := int64(0); offset < archive.Size; offset += size {
			part := make([]byte, min(size, archive.Size-offset))
			if n, err := reader.ReadAt(part, offset); n != len(part) || err != nil {
				t.Fatalf("ReadAt(%d, %d) = %d, %v", len(part), offset, n, err)
			}
			out = append(out, part...)
		}
		return out
	}
	whole := read(archive.Size)
	if parts := read(777); !bytes.Equal(whole, parts) {
		t.Fatal("the archive read in parts is another one")
	}
	var names []string
	for entries := tar.NewReader(bytes.NewReader(whole)); ; {
		header, err := entries.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, header.Name)
		if header.Name == "src/deep/ünï.txt" {
			if body, _ := io.ReadAll(entries); string(body) != "content of ünï.txt" {
				t.Fatalf("body = %q", body)
			}
		}
	}
	if want := []string{"a.txt", "big.bin", "empty/", "src/", "src/deep/", "src/deep/ünï.txt", "src/" + long}; !slices.Equal(names, want) {
		t.Fatalf("names = %q", names)
	}
	reader := archive.Reader(openRoot(t, folder))
	defer reader.Close()
	if n, err := reader.ReadAt(make([]byte, 10), archive.Size-4); n != 4 || err != io.EOF {
		t.Fatalf("past the end: %d, %v", n, err)
	}
}

func TestArchiveNoticesAChangedFile(t *testing.T) {
	folder, _ := archiveFixture(t)
	archive, err := ScanArchive(openRoot(t, folder))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(folder, "a.txt"), time.Time{}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	reader := archive.Reader(openRoot(t, folder))
	defer reader.Close()
	if _, err := reader.ReadAt(make([]byte, archive.Size), 0); !errors.Is(err, ErrChanged) {
		t.Fatalf("err = %v", err)
	}
	if again, err := ScanArchive(openRoot(t, folder)); err != nil || again.Tag == archive.Tag {
		t.Fatalf("the changed folder has the same tag, %v", err)
	}
}
