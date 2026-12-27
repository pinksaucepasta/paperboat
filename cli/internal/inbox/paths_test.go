package inbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// restart forgets what is in memory, as a new process does.
func restart() {
	listed.Lock()
	listed.newer, listed.older = nil, nil
	listed.Unlock()
	pinned.Lock()
	pinned.roots = nil
	pinned.Unlock()
}

func listFolder(t *testing.T, root, path string) (files []File, leftOut bool) {
	t.Helper()
	files, total, leftOut, err := ListFolder(root, idIn(root, path), 1000)
	if err != nil || total != len(files) {
		t.Fatalf("ListFolder(%q) = %+v of %d, %v", path, files, total, err)
	}
	return files, leftOut
}

// refused fails unless every way to reach id says it is not there.
func refused(t *testing.T, root, id, what string) {
	t.Helper()
	_, findErr := Find(root, id)
	handle, _, openErr := Open(root, id)
	if handle != nil {
		handle.Close()
	}
	folder, _, folderErr := OpenFolder(root, id)
	if folder != nil {
		folder.Close()
	}
	_, sizeErr := Size(root, id)
	_, _, _, listErr := ListFolder(root, id, 10)
	for name, err := range map[string]error{"find": findErr, "open": openErr, "open folder": folderErr, "size": sizeErr,
		"list": listErr, "pin": Pin(root, id), "remove": Remove(root, id)} {
		if !errors.Is(err, ErrFileNotFound) {
			t.Errorf("%s: %s = %v", what, name, err)
		}
	}
	if files, err := Those(root, []string{id}); err != nil || len(files) != 0 {
		t.Errorf("%s: Those = %+v, %v", what, files, err)
	}
}

func nestedFixture(t *testing.T) (root string) {
	t.Helper()
	root, _ = folderFixture(t)
	writeFile(t, root, "project/src/deep/low.txt", "low", time.Now())
	return root
}

func TestNestedItemsAreListedFoundOpenedAndSized(t *testing.T) {
	root := nestedFixture(t)
	refused(t, root, idIn(root, "project/src/main.go"), "not listed yet")
	files, total, leftOut, err := ListFolder(root, idIn(root, "project"), 2)
	if err != nil || total != 3 || len(files) != 2 || leftOut || files[0].Name != ".git" || !files[1].Folder ||
		files[1].Path != "project/src" || files[1].ID != idIn(root, "project/src") {
		t.Fatalf("project = %+v of %d, left out %v, %v", files, total, leftOut, err)
	}
	files, leftOut = listFolder(t, root, "project/src")
	if leftOut || len(files) != 2 || files[0].Name != "deep" || files[0].Items != 1 || files[1].Path != "project/src/main.go" {
		t.Fatalf("src = %+v, left out %v", files, leftOut)
	}
	listFolder(t, root, "project/src/deep")
	id := idIn(root, "project/src/deep/low.txt")
	if file, err := Find(root, id); err != nil || file.Name != "low.txt" || file.Path != "project/src/deep/low.txt" || file.Size != 3 {
		t.Fatalf("find = %+v, %v", file, err)
	}
	handle, file, err := Open(root, id)
	if err != nil || file.ID != id || file.Path != "project/src/deep/low.txt" {
		t.Fatalf("open = %+v, %v", file, err)
	}
	body, err := io.ReadAll(handle)
	handle.Close()
	if err != nil || string(body) != "low" {
		t.Fatalf("body = %q, %v", body, err)
	}
	for path, want := range map[string]int64{"project/src/deep/low.txt": 3, "project/src": 15} {
		if size, err := Size(root, idIn(root, path)); err != nil || size != want {
			t.Fatalf("Size(%q) = %d, %v", path, size, err)
		}
	}
	those, err := Those(root, []string{id, idIn(root, "beside.txt"), id, idIn(root, "nothing")})
	if err != nil || len(those) != 2 {
		t.Fatalf("those = %+v, %v", those, err)
	}
	refused(t, root, idIn(root, "project/src/nothing"), "unknown")
}

func TestOnlyTheFirstFoldersOfALevelHaveTheirItemsCounted(t *testing.T) {
	root := t.TempDir()
	for i := range countedFolders + 1 {
		if err := os.MkdirAll(filepath.Join(root, "many", fmt.Sprintf("%03d", i), "inside"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	files, _ := listFolder(t, root, "many")
	if len(files) != countedFolders+1 || files[countedFolders-1].Items != 1 || files[countedFolders].Items != 0 {
		t.Fatalf("%d entries, %+v", len(files), files[countedFolders-1:])
	}
}

func TestRemoveDeletesOnlyTheNestedItemAndForgetsWhatWasUnderIt(t *testing.T) {
	root := nestedFixture(t)
	listFolder(t, root, "project")
	listFolder(t, root, "project/src")
	listFolder(t, root, "project/src/deep")
	gone := func(path string) {
		t.Helper()
		if _, err := os.Lstat(filepath.Join(root, path)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s is still there: %v", path, err)
		}
	}
	there := func(paths ...string) {
		t.Helper()
		for _, path := range paths {
			if _, err := os.Lstat(filepath.Join(root, path)); err != nil {
				t.Fatalf("%s: %v", path, err)
			}
		}
	}
	if err := Remove(root, idIn(root, "project/src/main.go")); err != nil {
		t.Fatal(err)
	}
	gone("project/src/main.go")
	there("project/src/deep/low.txt", "project/readme.md", "beside.txt")
	if err := Remove(root, idIn(root, "project/src")); err != nil {
		t.Fatal(err)
	}
	gone("project/src")
	there("project/readme.md", "project/.git/config", "beside.txt")
	if err := os.MkdirAll(filepath.Join(root, "project/src/deep"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "project/src/deep/low.txt", "again", time.Now())
	refused(t, root, idIn(root, "project/src/deep/low.txt"), "forgotten")
	there("project/src/deep/low.txt")
}

func TestHiddenFilesAreFilesLikeAnyOther(t *testing.T) {
	root := nestedFixture(t)
	writeFile(t, root, ".env", "top", time.Now())
	writeFile(t, root, "project/.env", "nested", time.Now())
	if files, total, err := Entries(root, 0, 10); err != nil || total != 3 || !slices.ContainsFunc(files, func(file File) bool { return file.Name == ".env" }) {
		t.Fatalf("top = %+v of %d, %v", files, total, err)
	}
	if files, leftOut := listFolder(t, root, "project"); leftOut || !slices.ContainsFunc(files, func(file File) bool { return file.Path == "project/.env" }) {
		t.Fatalf("project = %+v, left out %v", files, leftOut)
	}
	listFolder(t, root, "project/.git")
	if size, err := Size(root, idIn(root, "project/.git")); err != nil || size != 6 {
		t.Fatalf("Size(.git) = %d, %v", size, err)
	}
	for path, want := range map[string]string{".env": "top", "project/.env": "nested", "project/.git/config": "secret"} {
		id := idIn(root, path)
		handle, file, err := Open(root, id)
		if err != nil || file.Path != path {
			t.Fatalf("Open(%q) = %+v, %v", path, file, err)
		}
		body, err := io.ReadAll(handle)
		handle.Close()
		if size, sizeErr := Size(root, id); err != nil || sizeErr != nil || string(body) != want || size != int64(len(want)) {
			t.Fatalf("%q = %q (%d), %v, %v", path, body, size, err, sizeErr)
		}
		if err := Remove(root, id); err != nil {
			t.Fatalf("Remove(%q): %v", path, err)
		}
		if _, err := os.Lstat(filepath.Join(root, path)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%q is still there: %v", path, err)
		}
	}
}

// ownNames are files Paperboat itself keeps in the Inbox folder.
var ownNames = []string{journalName, journalLockName, linksName, linksLockName, "." + idKeyName + "123", journalName + rejectedInfix + "1",
	deliveryPrefix + "0123456789abcdef", transferPartPrefix + "self_0123456789abcdef" + transferPartSuffix, "." + linksName + "123"}

func TestOwnFilesAndPathsThatAreNoneAreNeverReached(t *testing.T) {
	root := nestedFixture(t)
	for _, name := range ownNames {
		writeFile(t, root, name, "{}", time.Now())
	}
	if files, total, err := Entries(root, 0, 20); err != nil || total != 2 {
		t.Fatalf("own files listed: %+v, %v", files, err)
	}
	kept := pinFile{Pins: map[string]pin{}}
	paths := append(slices.Clone(ownNames), "project/src/../readme.md", "project/../beside.txt", "../beside.txt",
		"project//readme.md", "./project/readme.md")
	for _, path := range paths {
		remember(root, []File{{ID: idIn(root, path), Path: path}})
		kept.Pins[idIn(root, path)] = pin{Path: path, At: time.Now()}
	}
	// A kept path under another path's id is not followed.
	kept.Pins[idIn(root, "project/other")] = pin{Path: "project/readme.md", At: time.Now()}
	body, err := json.Marshal(kept)
	if err != nil {
		t.Fatal(err)
	}
	for _, fromFile := range []bool{false, true} {
		if fromFile {
			restart()
			writeFile(t, root, linksName, string(body), time.Now())
		}
		for _, path := range append(paths, "project/other") {
			refused(t, root, idIn(root, path), path)
		}
	}
	for _, path := range append(slices.Clone(ownNames), "beside.txt", "project/readme.md") {
		if _, err := os.Stat(filepath.Join(root, path)); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
}

// Where the file system ignores case, another case names the same file.
func TestOwnFilesInAnotherCaseAreNeverListed(t *testing.T) {
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		t.Skip("only on windows and macOS: another case is another file here")
	}
	root := t.TempDir()
	for _, name := range ownNames {
		writeFile(t, root, strings.ToUpper(name), "{}", time.Now())
	}
	if files, total, err := Entries(root, 0, 20); err != nil || total != 0 {
		t.Fatalf("own files listed: %+v, %v", files, err)
	}
	for _, name := range ownNames {
		refused(t, root, idIn(root, strings.ToUpper(name)), name)
	}
}

func TestALinkPutWhereAListedItemWasIsRefused(t *testing.T) {
	root := nestedFixture(t)
	outside := t.TempDir()
	writeFile(t, outside, "main.go", "outside", time.Now())
	listFolder(t, root, "project")
	listFolder(t, root, "project/src")
	for _, path := range []string{"project/src/main.go", "project/src/deep", "project/readme.md"} {
		if err := Pin(root, idIn(root, path)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(filepath.Join(root, "project/src")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "project/src")); err != nil {
		t.Skipf("no links here: %v", err)
	}
	if err := os.Remove(filepath.Join(root, "project/readme.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "main.go"), filepath.Join(root, "project/readme.md")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"project/src/main.go", "project/src", "project/readme.md"} {
		refused(t, root, idIn(root, path), path)
	}
	if files, leftOut := listFolder(t, root, "project"); len(files) != 1 || files[0].Name != ".git" || !leftOut {
		t.Fatalf("links listed: %+v, left out %v", files, leftOut)
	}
	if body, err := os.ReadFile(filepath.Join(outside, "main.go")); err != nil || string(body) != "outside" {
		t.Fatalf("the link's target changed: %q, %v", body, err)
	}
}

func TestPinnedItemsSurviveARestart(t *testing.T) {
	root := nestedFixture(t)
	links := filepath.Join(root, linksName)
	if err := Pin(root, idIn(root, "beside.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(links); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a delivered file needs no pin: %v", err)
	}
	listFolder(t, root, "project")
	listFolder(t, root, "project/src")
	if err := Pin(root, idIn(root, "project/src/main.go")); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		requirePrivateFile(t, links)
	}
	restart()
	if file, err := Find(root, idIn(root, "project/src/main.go")); err != nil || file.Path != "project/src/main.go" {
		t.Fatalf("pinned = %+v, %v", file, err)
	}
	refused(t, root, idIn(root, "project/readme.md"), "listed, not pinned")
	if files, _, err := Entries(root, 0, 10); err != nil || len(files) != 2 {
		t.Fatalf("the link paths are listed: %+v, %v", files, err)
	}
}

func TestOldPinsGoAndABrokenPinsFileIsMadeAnew(t *testing.T) {
	root := nestedFixture(t)
	old, fresh, added := idIn(root, "project/readme.md"), idIn(root, "project/src/main.go"), idIn(root, "project/src/deep")
	body, err := json.Marshal(pinFile{Pins: map[string]pin{
		old:   {Path: "project/readme.md", At: time.Now().Add(-26 * time.Hour)},
		fresh: {Path: "project/src/main.go", At: time.Now().Add(-24 * time.Hour)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, linksName, string(body), time.Now())
	refused(t, root, old, "expired")
	listFolder(t, root, "project")
	listFolder(t, root, "project/src")
	if err := Pin(root, added); err != nil {
		t.Fatal(err)
	}
	pins, err := readPins(root)
	if err != nil || len(pins) != 2 || pins[fresh].Path == "" || pins[added].Path == "" {
		t.Fatalf("pins = %+v, %v", pins, err)
	}

	writeFile(t, root, linksName, `{"pins":`, time.Now())
	restart()
	refused(t, root, fresh, "broken file")
	listFolder(t, root, "project")
	if err := Pin(root, idIn(root, "project/src")); err != nil {
		t.Fatal(err)
	}
	restart()
	if _, err := Find(root, idIn(root, "project/src")); err != nil {
		t.Fatal(err)
	}
}

func TestAFreshPinIsNotWrittenAgain(t *testing.T) {
	root := nestedFixture(t)
	listFolder(t, root, "project")
	id, links := idIn(root, "project/readme.md"), filepath.Join(root, linksName)
	written := func() os.FileInfo {
		t.Helper()
		if err := Pin(root, id); err != nil {
			t.Fatal(err)
		}
		info, err := os.Lstat(links)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	first := written()
	if !os.SameFile(first, written()) {
		t.Fatal("a fresh pin wrote the file again")
	}
	pinned.Lock()
	pinned.roots[root][id] = pin{Path: "project/readme.md", At: time.Now().Add(-pinFresh)}
	pinned.Unlock()
	if os.SameFile(first, written()) {
		t.Fatal("an older pin was not renewed: the new link would outlive it")
	}
}

func TestPinsAreBounded(t *testing.T) {
	pins := map[string]pin{}
	start := time.Now()
	for i := range pinLimit + 2 {
		pins[fmt.Sprintf("%016d", i)] = pin{At: start.Add(time.Duration(i))}
	}
	boundPins(pins)
	if _, oldest := pins[fmt.Sprintf("%016d", 1)]; len(pins) != pinLimit || oldest {
		t.Fatalf("%d pins, the second oldest kept: %v", len(pins), oldest)
	}
}

func TestConcurrentPinsLoseNone(t *testing.T) {
	root := nestedFixture(t)
	const count = 100
	for i := range count {
		writeFile(t, root, fmt.Sprintf("project/src/%03d.txt", i), "x", time.Now())
	}
	listFolder(t, root, "project")
	listFolder(t, root, "project/src")
	var group sync.WaitGroup
	for i := range count {
		group.Add(1)
		go func() {
			defer group.Done()
			if err := Pin(root, idIn(root, fmt.Sprintf("project/src/%03d.txt", i))); err != nil {
				t.Error(err)
			}
		}()
	}
	group.Wait()
	restart()
	for i := range count {
		if _, err := Find(root, idIn(root, fmt.Sprintf("project/src/%03d.txt", i))); err != nil {
			t.Fatalf("pin %d lost: %v", i, err)
		}
	}
}
