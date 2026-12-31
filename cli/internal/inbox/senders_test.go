package inbox

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAnItemNamesItsSenderWhileItIsTheOneThatArrived(t *testing.T) {
	root := t.TempDir()
	arrived := time.Now().Add(-time.Hour)
	ana := Sender{Name: "Ana", Machine: "laptop"}
	sender := func(name string) string {
		t.Helper()
		files, _, err := Entries(root, 0, ScanLimit)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if file.Name == name {
				those, err := Those(root, []string{file.ID})
				if err != nil || len(those) != 1 || those[0].Sender != file.Sender {
					t.Fatalf("%s is from %q in the list and %+v by its id (%v)", name, file.Sender, those, err)
				}
				return file.Sender.String()
			}
		}
		t.Fatalf("%s is not listed", name)
		return ""
	}
	note := func(name string, from Sender) {
		t.Helper()
		if err := NoteSender(filepath.Join(root, name), from); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"sent.txt", "browser.txt", "copied.txt", "replaced.txt", "renamed.txt", "removed.txt"} {
		writeFile(t, root, name, "content", arrived)
	}
	if err := os.Mkdir(filepath.Join(root, "folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	note("copied.txt", Sender{})
	if _, err := os.Lstat(filepath.Join(root, sendersName)); !os.IsNotExist(err) {
		t.Fatalf("nobody was written down: %v", err)
	}
	for _, name := range []string{"sent.txt", "folder", "replaced.txt", "renamed.txt", "removed.txt"} {
		note(name, ana)
	}
	note("browser.txt", Sender{Name: "Ben\x1b[31m\nBig"})
	for name, want := range map[string]string{"sent.txt": "Ana on laptop", "folder": "Ana on laptop", "browser.txt": "Ben [31m Big", "copied.txt": ""} {
		if got := sender(name); got != want {
			t.Errorf("%s is from %q, want %q", name, got, want)
		}
	}
	writeFile(t, root, "replaced.txt", "another", arrived.Add(time.Minute))
	if err := os.Rename(filepath.Join(root, "renamed.txt"), filepath.Join(root, "new name.txt")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"replaced.txt", "new name.txt"} {
		if got := sender(name); got != "" {
			t.Errorf("%s, put there by hand, is from %q", name, got)
		}
	}
	if err := Remove(root, idIn(root, "removed.txt")); err != nil {
		t.Fatal(err)
	}
	folder, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer folder.Close()
	if items, err := readSenders(folder); err != nil || items["removed.txt"].Name != "" || items["sent.txt"].Name != "Ana" {
		t.Errorf("after a removal: %+v (%v)", items, err)
	}
	note("sent.txt", ana) // what was replaced or renamed by hand goes with the next arrival
	if items, err := readSenders(folder); err != nil || len(items) != 3 {
		t.Errorf("after the next arrival: %+v (%v)", items, err)
	}
}

func TestSendersAreBounded(t *testing.T) {
	root := t.TempDir()
	folder, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer folder.Close()
	at := time.Now().Add(-time.Hour)
	for i := range sendersLimit + 1 {
		writeFile(t, root, fmt.Sprintf("%04d.txt", i), "x", at)
	}
	if err := changeSenders(root, func(folder *os.Root, items map[string]sentItem) error {
		for i := range sendersLimit {
			info, err := folder.Lstat(fmt.Sprintf("%04d.txt", i))
			if err != nil {
				return err
			}
			file := fileOf(info)
			items[file.Name] = sentItem{Sender: Sender{Name: "Ana"}, Size: file.Size, Modified: file.ReceivedAt, At: at.Add(time.Duration(i) * time.Second)}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	last := fmt.Sprintf("%04d.txt", sendersLimit)
	if err := NoteSender(filepath.Join(root, last), Sender{Name: "Ana"}); err != nil {
		t.Fatal(err)
	}
	items, err := readSenders(folder)
	if err != nil || len(items) != sendersLimit || items["0000.txt"].Name != "" || items[last].Name != "Ana" {
		t.Fatalf("%d senders are kept (%v), the oldest %+v", len(items), err, items["0000.txt"])
	}
}
