package tunnelmanager

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox/inboxtest"
)

func sharedFolderFixture(t *testing.T) (func() (string, error), string) {
	t.Helper()
	root := inboxtest.Key(t, t.TempDir())
	files := map[string]string{
		"site/index.html": "<script>alert(1)</script>", "site/docs/a b.txt": "a b", "site/docs/tool.exe": "MZ",
		"site/.env": "env", "site/docs/.git/config": "git", "outside.txt": "outside",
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
	return func() (string, error) { return root, nil }, inboxtest.FileID("site")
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
	for _, want := range []string{"<h1 title=\"site\">site</h1>", `href="./docs/"`, `href="./index.html"`, `href="./.env"`, `href="./?zip"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	for _, never := range []string{"out.txt", ">up<", "<img", "<script", `href="javascript`} {
		if strings.Contains(page, never) {
			t.Errorf("the page has %s", never)
		}
	}
	if runtime.GOOS != "windows" && (!strings.Contains(page, "&lt;img src=x onerror=alert(1)&gt;.txt") || !strings.Contains(page, `href="./javascript:alert%281%29"`) && !strings.Contains(page, `href="./javascript:alert(1)"`)) {
		t.Errorf("odd names: %s", page)
	}
	if _, page := getShared(t, root, id, "/docs/"); !strings.Contains(page, `href="./a%20b.txt"`) || !strings.Contains(page, `href="./.git/"`) || !strings.Contains(page, `href="../"`) || !strings.Contains(page, `href="./?zip"`) {
		t.Errorf("nested page: %s", page)
	}
	if response, _ := getShared(t, root, id, "/docs"); response.StatusCode != http.StatusFound || response.Header.Get("Location") != "./docs/" {
		t.Errorf("a folder without a slash: %d %q", response.StatusCode, response.Header.Get("Location"))
	}
}

func TestSharedFolderFilesFollowTheRulesOfASharedFile(t *testing.T) {
	root, id := sharedFolderFixture(t)
	for path, want := range map[string]string{"/index.html": "<script>alert(1)</script>", "/docs/a%20b.txt": "a b", "/docs/tool.exe": "MZ"} {
		response, body := getShared(t, root, id, path)
		if body != want || response.Header.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(response.Header.Get("Content-Disposition"), "attachment") {
			t.Fatalf("%s: %q %v", path, body, response.Header)
		}
	}
	for _, path := range []string{"/../outside.txt", "/docs/../../outside.txt", "/%2e%2e/outside.txt", "/..%2Foutside.txt", "//outside.txt", "/out.txt", "/up/outside.txt", "/up/", "/missing", "/index.html/", "/docs//", "/."} {
		response, body := getShared(t, root, id, path)
		if response.StatusCode != http.StatusNotFound || strings.Contains(body, "outside") {
			t.Errorf("%s: %d %q", path, response.StatusCode, body)
		}
	}
	for path, want := range map[string]string{"/.env": "env", "/docs/.git/config": "git"} {
		if response, body := getShared(t, root, id, path); response.StatusCode != http.StatusOK || body != want {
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
	if response.ContentLength != int64(len(body)) || response.Header.Get("Accept-Ranges") != "none" {
		t.Fatalf("length %d of %d, %v", response.ContentLength, len(body), response.Header)
	}
	want := map[string]string{"site/": "", "site/.env": "env", "site/docs/": "", "site/docs/.git/": "", "site/docs/.git/config": "git", "site/docs/a b.txt": "a b", "site/docs/tool.exe": "MZ", "site/index.html": "<script>alert(1)</script>"}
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
	// A page inside has its own zip.
	response, body = getShared(t, root, id, "/docs/?zip")
	if got := zipNames(t, body); !slices.Equal(got, []string{"docs/", "docs/.git/", "docs/.git/config", "docs/a b.txt", "docs/tool.exe"}) || !strings.Contains(response.Header.Get("Content-Disposition"), "docs.zip") {
		t.Fatalf("docs zip: %q %v", got, response.Header)
	}
	head := fileRequest(t, root, id, "HEAD /?zip HTTP/1.1\r\nHost: x\r\n\r\n")
	if head.StatusCode != http.StatusOK || head.Header.Get("Content-Type") != "application/zip" {
		t.Fatalf("head: %d %v", head.StatusCode, head.Header)
	}
}

// Entries chosen on a page come as one zip, a single file as itself; nothing that the page does not list can be chosen.
func TestChosenEntriesOfASharedFolder(t *testing.T) {
	root, id := sharedFolderFixture(t)
	folder, _ := root()
	_, page := getShared(t, root, id, "/")
	for _, name := range []string{"index.html", ".env", "docs"} {
		if !strings.Contains(page, `name="zip" value="`+name+`"`) {
			t.Errorf("%s cannot be chosen", name)
		}
	}
	for path, want := range map[string][]string{
		"/?zip=index.html&zip=docs&zip=docs": {"docs/", "docs/.git/", "docs/.git/config", "docs/a b.txt", "docs/tool.exe", "index.html"},
		"/docs/?zip=a+b.txt&zip=tool.exe":    {"a b.txt", "tool.exe"},
		"/docs/?zip=.git":                    {".git/", ".git/config"},
	} {
		response, body := getShared(t, root, id, path)
		got := zipNames(t, body)
		slices.Sort(got)
		if response.StatusCode != http.StatusOK || !slices.Equal(got, want) {
			t.Errorf("%s: %d %q", path, response.StatusCode, got)
		}
	}
	if response, _ := getShared(t, root, id, "/docs/?zip=a+b.txt"); response.StatusCode != http.StatusFound || response.Header.Get("Location") != "./a%20b.txt" {
		t.Errorf("one file: %d %q", response.StatusCode, response.Header.Get("Location"))
	}
	for _, path := range []string{"/?zip=..", "/?zip=.", "/?zip=", "/?zip=../outside.txt", "/?zip=docs/tool.exe", "/?zip=out.txt", "/?zip=up", "/?zip=index.html&zip=missing"} {
		if response, body := getShared(t, root, id, path); response.StatusCode != http.StatusNotFound || strings.Contains(body, "outside") {
			t.Errorf("%s: %d %q", path, response.StatusCode, body)
		}
	}
	// Several shared items choose by the names their page gives them.
	if err := os.WriteFile(filepath.Join(folder, "private.txt"), []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	ids := id + "," + inboxtest.FileID("outside.txt")
	if _, body := getShared(t, root, ids, "/?zip=site&zip=private.txt"); slices.Contains(zipNames(t, body), "private.txt") || slices.Contains(zipNames(t, body), "outside.txt") {
		t.Errorf("chosen items: %q", zipNames(t, body))
	}
	if response, _ := getShared(t, root, ids, "/?zip=outside.txt"); response.Header.Get("Location") != "./outside.txt" {
		t.Errorf("one item: %d %v", response.StatusCode, response.Header)
	}
	if response, _ := getShared(t, root, ids, "/?zip=private.txt"); response.StatusCode != http.StatusNotFound {
		t.Errorf("an item not shared: %d", response.StatusCode)
	}
}

func zipNames(t *testing.T, body string) []string {
	t.Helper()
	archive, err := zip.NewReader(strings.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range archive.File {
		names = append(names, entry.Name)
	}
	return names
}

// Items of different folders may share a name: each gets one of its own, in the order of the link's ids.
func TestSeveralSharedItemsOfOneName(t *testing.T) {
	dir := inboxtest.Key(t, t.TempDir())
	for name, body := range map[string]string{"one/photo.jpg": "first", "two/photo.jpg": "second", "two/private.txt": "private", "one/a/x.txt": "x", "two/A/y.txt": "y", "one/.env": "one", "two/.env": "two"} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(body), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	for _, folder := range []string{"one", "two"} { // the machine knows the ids of what it has listed
		if _, _, _, err := inbox.ListFolder(dir, inboxtest.FileID(folder), 10); err != nil {
			t.Fatal(err)
		}
	}
	root := func() (string, error) { return dir, nil }
	ids := strings.Join([]string{inboxtest.FileID("one/photo.jpg"), inboxtest.FileID("two/photo.jpg"), inboxtest.FileID("one/a"), inboxtest.FileID("two/A"), inboxtest.FileID("one/.env"), inboxtest.FileID("two/.env")}, ",")
	_, page := getShared(t, root, ids, "/")
	for _, want := range []string{`href="./photo.jpg"`, `href="./photo%20%282%29.jpg"`, `href="./a/"`, `href="./A%20%282%29/"`, `href="./.env"`, `href="./.env%20%282%29"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s: %s", want, page)
		}
	}
	for path, want := range map[string]string{"/photo.jpg": "first", "/photo%20(2).jpg": "second", "/a/x.txt": "x", "/A%20(2)/y.txt": "y", "/.env": "one", "/.env%20(2)": "two"} {
		response, body := getShared(t, root, ids, path)
		if response.StatusCode != http.StatusOK || body != want {
			t.Errorf("%s: %d %q", path, response.StatusCode, body)
		}
	}
	if response, _ := getShared(t, root, ids, "/photo%20(2).jpg"); !strings.HasSuffix(response.Header.Get("Content-Disposition"), "''photo%20%282%29.jpg") {
		t.Errorf("saved as %q", response.Header.Get("Content-Disposition"))
	}
	for _, path := range []string{"/private.txt", "/two/private.txt", "/one/photo.jpg"} {
		if response, _ := getShared(t, root, ids, path); response.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d", path, response.StatusCode)
		}
	}
	_, body := getShared(t, root, ids, "/?zip")
	got := zipNames(t, body)
	slices.Sort(got)
	if want := []string{".env", ".env (2)", "A (2)/", "A (2)/y.txt", "a/", "a/x.txt", "photo (2).jpg", "photo.jpg"}; !slices.Equal(got, want) {
		t.Fatalf("the zip has %q", got)
	}
}

// TestFolderPageForBrowser writes the pages a visitor sees, for a screenshot with PB_FOLDER_PAGE_OUT=dir; otherwise it only checks that they open.
func TestFolderPageForBrowser(t *testing.T) {
	out := os.Getenv("PB_FOLDER_PAGE_OUT")
	if out == "" {
		out = t.TempDir()
	}
	dir := inboxtest.Key(t, t.TempDir())
	files := map[string]int64{
		"Holiday photos/IMG_0001.jpg": 2_480_000, "Holiday photos/IMG_0002.jpg": 3_910_000, "Holiday photos/beach.mp4": 184_000_000,
		"Holiday photos/itinerary.pdf": 128_400, "Holiday photos/notes.txt": 912, "Holiday photos/empty.log": 0,
		"Holiday photos/booking-confirmation.html": 48_000, "Report.pdf": 1_250_000, "todo.txt": 40,
		"Holiday photos/The whole family on the last evening by the harbour, just before the storm came in (edited, final version 3).jpg": 5_600_000,
		"Holiday photos/.env": 120, "Holiday photos/Day 1/a.jpg": 10, "Holiday photos/Day 2/b.jpg": 10, "Holiday photos/Videos/c.mp4": 10,
	}
	for name, size := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, nil, 0o600), os.Truncate(path, size)); err != nil {
			t.Fatal(err)
		}
	}
	items := []string{inboxtest.FileID("Holiday photos"), inboxtest.FileID("Report.pdf"), inboxtest.FileID("todo.txt")}
	for page, ids := range map[string][]string{"folder.html": items[:1], "items.html": items} {
		recorder := httptest.NewRecorder()
		sharedFileHandler(dir, ids).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", page, recorder.Code, recorder.Body)
		}
		if err := os.WriteFile(filepath.Join(out, page), recorder.Body.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSeveralSharedItems(t *testing.T) {
	root, site := sharedFolderFixture(t)
	folder, _ := root()
	ids := site + "," + inboxtest.FileID("outside.txt") + "," + inboxtest.FileID(".env")
	for name, body := range map[string]string{"private.txt": "private", ".env": "top"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	response, page := getShared(t, root, ids, "/")
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatalf("page: %d %v", response.StatusCode, response.Header)
	}
	for _, want := range []string{">Shared files</h1>", `href="./site/"`, `href="./outside.txt"`, `href="./.env"`, `href="./?zip"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	if strings.Contains(page, "private.txt") {
		t.Error("the page lists a file that is not shared")
	}
	if _, page := getShared(t, root, ids, "/site/docs/"); !strings.Contains(page, ">docs</h1>") || !strings.Contains(page, `href="./?zip"`) || !strings.Contains(page, `href="./a%20b.txt"`) {
		t.Errorf("nested page: %s", page)
	}
	if response, _ := getShared(t, root, ids, "/site"); response.StatusCode != http.StatusFound || response.Header.Get("Location") != "./site/" {
		t.Errorf("a folder without a slash: %d %q", response.StatusCode, response.Header.Get("Location"))
	}
	for path, want := range map[string]string{"/outside.txt": "outside", "/site/docs/a%20b.txt": "a b", "/.env": "top", "/site/.env": "env"} {
		if response, body := getShared(t, root, ids, path); response.StatusCode != http.StatusOK || body != want {
			t.Errorf("%s: %d %q", path, response.StatusCode, body)
		}
	}
	for _, path := range []string{"/private.txt", "/site/../private.txt", "/site/../outside.txt", "/site/%2e%2e/private.txt", "/site/out.txt", "/site/up/private.txt", "/outside.txt/", "/outside.txt/x", "/.", "//", "/site//"} {
		if response, body := getShared(t, root, ids, path); response.StatusCode != http.StatusNotFound || strings.Contains(body, "private") {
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
	if !names["outside.txt"] || !names["site/"] || !names["site/docs/a b.txt"] || !names[".env"] || !names["site/.env"] || names["private.txt"] || names["site/out.txt"] {
		t.Fatalf("the zip has %v", names)
	}
	// What is deleted meanwhile leaves the page; the link ends with the last of them.
	if err := os.RemoveAll(filepath.Join(folder, "site")); err != nil {
		t.Fatal(err)
	}
	if response, page := getShared(t, root, ids, "/"); response.StatusCode != http.StatusOK || strings.Contains(page, "site/") || !strings.Contains(page, "outside.txt") {
		t.Errorf("one left: %d %s", response.StatusCode, page)
	}
	if err := errors.Join(os.Remove(filepath.Join(folder, "outside.txt")), os.Remove(filepath.Join(folder, ".env"))); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/", "/?zip"} {
		if response, _ := getShared(t, root, ids, path); response.StatusCode != http.StatusNotFound {
			t.Errorf("none left, %s: %d", path, response.StatusCode)
		}
	}
}

// The receipt journal and the share links' paths are Paperboat's own: no link reaches them, whatever id it names.
func TestPaperboatsOwnFilesAreNeverShared(t *testing.T) {
	dir := inboxtest.Key(t, t.TempDir())
	own := []string{".paperboat-receipts.json", ".paperboat-links.json"}
	for _, name := range append([]string{"a.txt"}, own...) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root := func() (string, error) { return dir, nil }
	for _, name := range own {
		if response, _ := getShared(t, root, inboxtest.FileID(name), "/"); response.StatusCode != http.StatusNotFound {
			t.Errorf("a link to %s: %d", name, response.StatusCode)
		}
		ids := inboxtest.FileID("a.txt") + "," + inboxtest.FileID(name)
		if _, page := getShared(t, root, ids, "/"); strings.Contains(page, "paperboat-") || !strings.Contains(page, "a.txt") {
			t.Errorf("the page of a link with %s: %s", name, page)
		}
		if response, _ := getShared(t, root, ids, "/"+name); response.StatusCode != http.StatusNotFound {
			t.Errorf("/%s: %d", name, response.StatusCode)
		}
		if _, body := getShared(t, root, ids, "/?zip"); !slices.Equal(zipNames(t, body), []string{"a.txt"}) {
			t.Errorf("the zip of a link with %s has %q", name, zipNames(t, body))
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
