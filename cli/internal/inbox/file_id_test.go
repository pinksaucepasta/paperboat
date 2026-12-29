package inbox

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// idIn is FileID for a test, whose Inbox folder is always there.
func idIn(root, path string) string {
	id, err := FileID(root, path)
	if err != nil {
		panic(err)
	}
	return id
}

func TestFileIDsTellNothingAboutTheName(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	for _, folder := range []string{root, other} {
		if err := os.WriteFile(filepath.Join(folder, "salary.pdf"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Two processes that ask an Inbox for the first time get one key.
	ids := make([]string, 8)
	var asked sync.WaitGroup
	for i := range ids {
		asked.Go(func() { ids[i] = idIn(root, "salary.pdf") })
	}
	asked.Wait()
	for _, id := range ids {
		if id != ids[0] || !ValidFileID(id) {
			t.Fatalf("ids = %q", ids)
		}
	}
	// The same name in another Inbox has another id, so a name cannot be tried against one.
	if idIn(other, "salary.pdf") == ids[0] {
		t.Fatal("two Inboxes give a name the same id")
	}
	files, total, err := Entries(root, 0, 10)
	if err != nil || total != 1 || files[0].ID != ids[0] {
		t.Fatalf("listed %+v, %d, %v: the key must not be listed, and the ids agree", files, total, err)
	}
	// A person emptied the folder: it gets a new key.
	if err := os.Remove(filepath.Join(root, idKeyName)); err != nil {
		t.Fatal(err)
	}
	if again := idIn(root, "salary.pdf"); again == ids[0] || again != idIn(root, "salary.pdf") {
		t.Fatalf("a new key gives %q, before %q", again, ids[0])
	}
	if info, err := os.Stat(filepath.Join(root, idKeyName)); err != nil || info.Size() != 32 {
		t.Fatalf("the key file: %v, %v", info, err)
	}
}

// A full or read-only disk: files can still be listed and deleted, by ids this process keeps.
func TestFileIDsWithoutAPlaceForTheKey(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, idKeyName, "in the way"), 0o700); err != nil {
		t.Fatal(err)
	}
	files, _, err := Entries(root, 0, 10)
	if err != nil || len(files) != 1 {
		t.Fatalf("listed %+v, %v", files, err)
	}
	if err := Remove(root, files[0].ID); err != nil {
		t.Fatal(err)
	}
}
