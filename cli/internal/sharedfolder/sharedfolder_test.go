package sharedfolder

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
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

func TestOpenGivesFilesAndFoldersInside(t *testing.T) {
	folder := t.TempDir()
	write(t, filepath.Join(folder, "css", "site.css"))
	file, info, err := Open(folder, "css/site.css")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if body, _ := io.ReadAll(file); string(body) != "content of site.css" || !info.Mode().IsRegular() {
		t.Fatalf("body = %q, info = %v", body, info)
	}
	write(t, filepath.Join(folder, "vendors~main.js")) // not a Windows short name
	for _, name := range []string{".", "css", "vendors~main.js"} {
		file, info, err := Open(folder, name)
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
		if file, _, err := Open(folder, name); err == nil {
			file.Close()
			t.Errorf("Open(%q) opened a file that is not shared", name)
		}
	}
	if _, _, err := Open(folder, ".env"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a hidden file answers %v, want not found", err)
	}
}
