package sharedfolder

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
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

func TestOpenRefusesOutsideAndLinks(t *testing.T) {
	parent := t.TempDir()
	folder := filepath.Join(parent, "site")
	write(t, filepath.Join(parent, "outside.txt"))
	write(t, filepath.Join(folder, "page.txt"))
	hidden := []string{".env", ".git/config", "docs/.private/a.txt"}
	for _, name := range hidden {
		write(t, filepath.Join(folder, filepath.FromSlash(name)))
	}
	names := []string{"", "/page.txt", "../outside.txt", "docs/../../outside.txt", "./page.txt", "page.txt/", "missing.txt", "page.txt\x00"}
	if runtime.GOOS == "windows" {
		names = append(names, `..\outside.txt`, "page.txt::$DATA", filepath.ToSlash(filepath.Join(parent, "outside.txt")))
	}
	for link, target := range map[string]string{"out.txt": filepath.Join(parent, "outside.txt"), "up": "..", "in.txt": "page.txt", ".link": ".env"} {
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
	// A leading dot makes a file no less shared.
	for _, name := range hidden {
		file, _, err := Open(openRoot(t, folder), name)
		if err != nil {
			t.Fatalf("Open(%q): %v", name, err)
		}
		file.Close()
	}
	if _, _, err := Open(openRoot(t, folder), "missing.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing file answers %v, want not found", err)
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

func TestListSharedSaysWhetherItLeftALinkOut(t *testing.T) {
	folder := t.TempDir()
	write(t, filepath.Join(folder, "a.txt"))
	write(t, filepath.Join(folder, "b.txt"))
	list := func(limit int) (int, bool) {
		file, _, err := Open(openRoot(t, folder), ".")
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		infos, leftOut, err := ListShared(file, limit)
		if err != nil {
			t.Fatal(err)
		}
		return len(infos), leftOut
	}
	// What is beyond the limit is not "left out".
	for limit, want := range map[int]int{10: 2, 1: 1} {
		if count, leftOut := list(limit); count != want || leftOut {
			t.Fatalf("limit %d: %d, left out %v", limit, count, leftOut)
		}
	}
	write(t, filepath.Join(folder, ".env"))
	want := 3
	if runtime.GOOS != "windows" {
		write(t, filepath.Join(folder, `no\path`)) // no path can name it; it is not a link either
	}
	if count, leftOut := list(10); count != want || leftOut {
		t.Fatalf("with a hidden file: %d, left out %v", count, leftOut)
	}
	if err := os.Symlink("a.txt", filepath.Join(folder, "link.txt")); err != nil {
		t.Skipf("no links here: %v", err)
	}
	if count, leftOut := list(10); count != want || !leftOut {
		t.Fatalf("with a link: %d, left out %v", count, leftOut)
	}
}

// archiveFixture is a folder with nested, empty, dot-named and linked entries and a long name.
func archiveFixture(t *testing.T) (folder, long string) {
	t.Helper()
	folder = filepath.Join(t.TempDir(), "proj")
	long = string(bytes.Repeat([]byte("n"), 150)) + ".txt"
	for _, name := range []string{"a.txt", "src/deep/ünï.txt", "src/" + long, ".env", ".git/config", "src/.env"} {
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

func folderSource(name, folder string) Source {
	return Source{Name: name, Folder: func() (*os.Root, error) { return os.OpenRoot(folder) }}
}

// readArchive reads a new layout of sources in pieces of size.
func readArchive(t *testing.T, size int64, sources ...Source) []byte {
	t.Helper()
	archive, err := ScanArchive(sources...)
	if err != nil {
		t.Fatal(err)
	}
	reader := archive.Reader(context.Background())
	defer reader.Close()
	out := make([]byte, 0, archive.Size)
	for offset := int64(0); offset < archive.Size; offset += size {
		part := make([]byte, min(size, archive.Size-offset))
		if n, err := reader.ReadAt(part, offset); n != len(part) || err != nil {
			t.Fatalf("ReadAt(%d, %d) = %d, %v", len(part), offset, n, err)
		}
		out = append(out, part...)
	}
	if n, err := reader.ReadAt(make([]byte, 10), archive.Size-4); n != 4 || err != io.EOF {
		t.Fatalf("past the end: %d, %v", n, err)
	}
	return out
}

func TestArchiveIsAZipOfItsSources(t *testing.T) {
	folder, long := archiveFixture(t)
	note := filepath.Join(t.TempDir(), "note.txt")
	write(t, note)
	sources := []Source{folderSource("proj", folder), {Name: "note (2).txt", File: func() (*os.File, error) { return os.Open(note) }}}
	whole := readArchive(t, 1<<30, sources...)
	if parts := readArchive(t, 777, sources...); !bytes.Equal(whole, parts) {
		t.Fatal("the archive read in parts is another one")
	}
	archive, err := zip.NewReader(bytes.NewReader(whole), int64(len(whole)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range archive.File {
		names = append(names, entry.Name)
		content, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(content) // checks the crc too
		content.Close()
		if err != nil || entry.Name == "proj/src/deep/ünï.txt" && string(body) != "content of ünï.txt" || strings.HasSuffix(entry.Name, "/.env") && string(body) != "content of .env" || entry.Name == "note (2).txt" && string(body) != "content of note.txt" {
			t.Errorf("%s: %d bytes, %v", entry.Name, len(body), err)
		}
	}
	want := []string{"proj/", "proj/.env", "proj/.git/", "proj/.git/config", "proj/a.txt", "proj/big.bin", "proj/empty/", "proj/src/", "proj/src/.env", "proj/src/deep/", "proj/src/deep/ünï.txt", "proj/src/" + long, "note (2).txt"}
	if !slices.Equal(names, want) {
		t.Fatalf("names = %q", names)
	}
}

func TestArchiveNoticesAChangedFile(t *testing.T) {
	folder, _ := archiveFixture(t)
	archive, err := ScanArchive(folderSource("proj", folder))
	if err != nil {
		t.Fatal(err)
	}
	reader := archive.Reader(context.Background())
	defer reader.Close()
	if _, err := reader.ReadAt(make([]byte, 10), 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(folder, "a.txt"), time.Time{}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.ReadAt(make([]byte, archive.Size-10), 10); !errors.Is(err, ErrChanged) {
		t.Fatalf("err = %v", err)
	}
	if again, err := ScanArchive(folderSource("proj", folder)); err != nil || again.Tag == archive.Tag {
		t.Fatalf("the changed folder has the same tag, %v", err)
	}
}

func TestSubOpensOnlySharedFolders(t *testing.T) {
	folder, _ := archiveFixture(t)
	root := openRoot(t, folder)
	for _, name := range []string{".", "src", "src/deep", ".git"} {
		sub, err := Sub(root, name)
		if err != nil {
			t.Fatalf("Sub(%q): %v", name, err)
		}
		sub.Close()
	}
	for _, name := range []string{"a.txt", "link.txt", "..", "src/missing"} {
		if sub, err := Sub(root, name); err == nil {
			sub.Close()
			t.Errorf("Sub(%q) opened", name)
		}
	}
}

// A folder laid out anew after a restart takes the crcs of the files read before from disk: only the others are read.
func TestArchiveKeepsItsSums(t *testing.T) {
	folder, sums := t.TempDir(), filepath.Join(t.TempDir(), "sums")
	write := func(name, body string) {
		t.Helper()
		path, at := filepath.Join(folder, name), time.Unix(1_700_000_000, 0)
		if err := errors.Join(os.WriteFile(path, []byte(body), 0o600), os.Chtimes(path, at, at)); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", "first")
	write("b.txt", "second")
	read := func(from func(size int64) int64) []byte {
		t.Helper()
		archive, err := ScanArchive(Source{Name: "folder", Folder: func() (*os.Root, error) { return os.OpenRoot(folder) }})
		if err != nil {
			t.Fatal(err)
		}
		if err := archive.KeepSums(sums); err != nil {
			t.Fatal(err)
		}
		reader := archive.Reader(t.Context())
		defer reader.Close()
		at := from(archive.Size)
		out, err := io.ReadAll(io.NewSectionReader(reader, at, archive.Size-at))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	end := func(size int64) int64 { return size - 150 } // in the central directory, which holds the crcs
	whole := read(func(int64) int64 { return 0 })
	want := whole[end(int64(len(whole))):]
	// The same size and time with other bytes: a crc read again would show.
	write("a.txt", "FIRST")
	write("b.txt", "SECOND")
	if got := read(end); !bytes.Equal(got, want) {
		t.Fatal("the files were read again")
	}
	// A record cut off by a crash is dropped, and that file read again.
	info, err := os.Stat(sums)
	if err != nil || info.Size() != 2*sumBytes {
		t.Fatalf("sums file: %v", err)
	}
	if err := os.Truncate(sums, 2*sumBytes-1); err != nil {
		t.Fatal(err)
	}
	if got := read(end); bytes.Equal(got, want) {
		t.Fatal("a crc without its record was not read again")
	}
	if info, err = os.Stat(sums); err != nil || info.Size() != 2*sumBytes {
		t.Fatalf("the sums file was not mended: %v", err)
	}
}
