package tunnelmanager

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
)

func sharedFolderFixture(t *testing.T) (func() (string, error), string) {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"site/index.html": "<script>alert(1)</script>", "site/docs/a b.txt": "a b", "site/docs/tool.exe": "MZ",
		"site/.env": "secret", "site/docs/.git/config": "secret", "outside.txt": "outside",
	}
	if runtime.GOOS != "windows" {
		files["site/<img src=x onerror=alert(1)>.txt"] = "html name"
		files["site/javascript:alert(1)"] = "colon name"
	}
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"out.txt": filepath.Join(root, "outside.txt"), "up": ".."} {
		if err := os.Symlink(target, filepath.Join(root, "site", link)); err != nil {
			t.Logf("no links here: %v", err)
		}
	}
	return func() (string, error) { return root, nil }, inbox.FileID("site")
}

func getShared(t *testing.T, root func() (string, error), id, path string) (*http.Response, string) {
	t.Helper()
	response := fileRequest(t, root, id, "GET "+path+" HTTP/1.1\r\nHost: x\r\n\r\n")
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return response, string(body)
}

func TestSharedFolderPages(t *testing.T) {
	root, id := sharedFolderFixture(t)
	response, page := getShared(t, root, id, "/")
	csp := response.Header.Get("Content-Security-Policy")
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/html; charset=utf-8" || response.Header.Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(csp, "default-src 'none'") {
		t.Fatalf("page: %d %v", response.StatusCode, response.Header)
	}
	for _, want := range []string{"<h1 title=\"site\">site</h1>", `href="./docs/"`, `href="./index.html"`, `href="./?zip"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	for _, never := range []string{".env", "out.txt", ">up<", "<img", "<script", `href="javascript`} {
		if strings.Contains(page, never) {
			t.Errorf("the page has %s", never)
		}
	}
	if runtime.GOOS != "windows" && (!strings.Contains(page, "&lt;img src=x onerror=alert(1)&gt;.txt") || !strings.Contains(page, `href="./javascript:alert%281%29"`) && !strings.Contains(page, `href="./javascript:alert(1)"`)) {
		t.Errorf("odd names: %s", page)
	}
	if _, page := getShared(t, root, id, "/docs/"); !strings.Contains(page, `href="./a%20b.txt"`) || !strings.Contains(page, `href="../"`) || !strings.Contains(page, `href="./../?zip"`) {
		t.Errorf("nested page: %s", page)
	}
	if response, _ := getShared(t, root, id, "/docs"); response.StatusCode != http.StatusFound || response.Header.Get("Location") != "./docs/" {
		t.Errorf("a folder without a slash: %d %q", response.StatusCode, response.Header.Get("Location"))
	}
}

func TestSharedFolderFilesFollowTheRulesOfASharedFile(t *testing.T) {
	root, id := sharedFolderFixture(t)
	response, body := getShared(t, root, id, "/index.html")
	if body != "<script>alert(1)</script>" || !strings.HasPrefix(response.Header.Get("Content-Security-Policy"), "sandbox;") || response.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("html: %q %v", body, response.Header)
	}
	if response, body := getShared(t, root, id, "/docs/a%20b.txt"); body != "a b" || !strings.HasPrefix(response.Header.Get("Content-Disposition"), "inline") {
		t.Fatalf("text: %q %v", body, response.Header)
	}
	if response, _ := getShared(t, root, id, "/docs/tool.exe"); !strings.HasPrefix(response.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("exe: %v", response.Header)
	}
	for _, path := range []string{"/../outside.txt", "/docs/../../outside.txt", "/%2e%2e/outside.txt", "/..%2Foutside.txt", "//outside.txt", "/.env", "/docs/.git/config", "/docs/.git/", "/out.txt", "/up/outside.txt", "/up/", "/missing", "/index.html/", "/docs//", "/."} {
		response, body := getShared(t, root, id, path)
		if response.StatusCode != http.StatusNotFound || strings.Contains(body, "secret") || strings.Contains(body, "outside") {
			t.Errorf("%s: %d %q", path, response.StatusCode, body)
		}
	}
	folder, _ := root()
	if err := os.RemoveAll(filepath.Join(folder, "site")); err != nil {
		t.Fatal(err)
	}
	if response, _ := getShared(t, root, id, "/"); response.StatusCode != http.StatusNotFound {
		t.Errorf("a deleted folder: %d", response.StatusCode)
	}
}

func TestSharedFolderZip(t *testing.T) {
	root, id := sharedFolderFixture(t)
	response, body := getShared(t, root, id, "/?zip")
	if response.Header.Get("Content-Type") != "application/zip" || !strings.Contains(response.Header.Get("Content-Disposition"), "site.zip") {
		t.Fatalf("headers %v", response.Header)
	}
	archive, err := zip.NewReader(bytes.NewReader([]byte(body)), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"site/docs/": "", "site/docs/a b.txt": "a b", "site/docs/tool.exe": "MZ", "site/index.html": "<script>alert(1)</script>"}
	if runtime.GOOS != "windows" {
		want["site/<img src=x onerror=alert(1)>.txt"] = "html name"
		want["site/javascript:alert(1)"] = "colon name"
	}
	var names []string
	for _, entry := range archive.File {
		names = append(names, entry.Name)
		file, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(file) // checks the CRC too
		if err != nil || string(content) != want[entry.Name] {
			t.Errorf("%s: %q, %v", entry.Name, content, err)
		}
		file.Close()
	}
	if len(names) != len(want) || slices.ContainsFunc(names, func(name string) bool { _, ok := want[name]; return !ok }) {
		t.Fatalf("the zip has %q", names)
	}
}

func TestSeveralSharedItems(t *testing.T) {
	root, site := sharedFolderFixture(t)
	folder, _ := root()
	ids := site + "," + inbox.FileID("outside.txt")
	if err := os.WriteFile(filepath.Join(folder, "private.txt"), []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	response, page := getShared(t, root, ids, "/")
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatalf("page: %d %v", response.StatusCode, response.Header)
	}
	for _, want := range []string{">Shared files</h1>", `href="./site/"`, `href="./outside.txt"`, `href="./?zip"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	if strings.Contains(page, "private.txt") {
		t.Error("the page lists a file that is not shared")
	}
	if _, page := getShared(t, root, ids, "/site/docs/"); !strings.Contains(page, ">docs</h1>") || !strings.Contains(page, `href="./../../?zip"`) || !strings.Contains(page, `href="./a%20b.txt"`) {
		t.Errorf("nested page: %s", page)
	}
	if response, _ := getShared(t, root, ids, "/site"); response.StatusCode != http.StatusFound || response.Header.Get("Location") != "./site/" {
		t.Errorf("a folder without a slash: %d %q", response.StatusCode, response.Header.Get("Location"))
	}
	for path, want := range map[string]string{"/outside.txt": "outside", "/site/docs/a%20b.txt": "a b"} {
		if response, body := getShared(t, root, ids, path); response.StatusCode != http.StatusOK || body != want {
			t.Errorf("%s: %d %q", path, response.StatusCode, body)
		}
	}
	for _, path := range []string{"/private.txt", "/site/../private.txt", "/site/../outside.txt", "/site/%2e%2e/private.txt", "/site/.env", "/site/out.txt", "/site/up/private.txt", "/outside.txt/", "/outside.txt/x", "/.", "//", "/site//"} {
		if response, body := getShared(t, root, ids, path); response.StatusCode != http.StatusNotFound || strings.Contains(body, "private") || strings.Contains(body, "secret") {
			t.Errorf("%s: %d %q", path, response.StatusCode, body)
		}
	}
	response, body := getShared(t, root, ids, "/?zip")
	archive, err := zip.NewReader(strings.NewReader(body), int64(len(body)))
	if err != nil || !strings.Contains(response.Header.Get("Content-Disposition"), "Shared%20files.zip") {
		t.Fatalf("zip: %v, %v", err, response.Header)
	}
	names := map[string]bool{}
	for _, entry := range archive.File {
		names[entry.Name] = true
	}
	if !names["outside.txt"] || !names["site/"] || !names["site/docs/a b.txt"] || names["private.txt"] || names["site/.env"] || names["site/out.txt"] {
		t.Fatalf("the zip has %v", names)
	}
	// What is deleted meanwhile leaves the page; the link ends with the last of them.
	if err := os.RemoveAll(filepath.Join(folder, "site")); err != nil {
		t.Fatal(err)
	}
	if response, page := getShared(t, root, ids, "/"); response.StatusCode != http.StatusOK || strings.Contains(page, "site/") || !strings.Contains(page, "outside.txt") {
		t.Errorf("one left: %d %s", response.StatusCode, page)
	}
	if err := os.Remove(filepath.Join(folder, "outside.txt")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/", "/?zip"} {
		if response, _ := getShared(t, root, ids, path); response.StatusCode != http.StatusNotFound {
			t.Errorf("none left, %s: %d", path, response.StatusCode)
		}
	}
}

func TestSharedFolderZipsAreBounded(t *testing.T) {
	root, id := sharedFolderFixture(t)
	for range cap(zipSlots) {
		zipSlots <- struct{}{}
	}
	response, _ := getShared(t, root, id, "/?zip")
	for range cap(zipSlots) {
		<-zipSlots
	}
	if response.StatusCode != http.StatusServiceUnavailable || response.Header.Get("Retry-After") == "" {
		t.Fatalf("one too many: %d %v", response.StatusCode, response.Header)
	}
	if response, _ := getShared(t, root, id, "/?zip"); response.StatusCode != http.StatusOK {
		t.Fatalf("after the others ended: %d", response.StatusCode)
	}
}
