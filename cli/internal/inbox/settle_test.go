package inbox

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The Inbox holds files people received: uninstall keeps it only when it has some, and removes an empty one.
func TestUninstallRemovesAnEmptyInboxAndKeepsOneWithFiles(t *testing.T) {
	home := t.TempDir()
	inbox := filepath.Join(home, "Paperboat", "Inbox")
	if err := os.MkdirAll(filepath.Join(inbox, "from-laptop"), 0o700); err != nil {
		t.Fatal(err)
	}
	if kept := Settle([]string{inbox}); len(kept) != 0 {
		t.Fatalf("empty Inbox kept: %v", kept)
	}
	if _, err := os.Stat(filepath.Join(home, "Paperboat")); !os.IsNotExist(err) {
		t.Fatalf("empty ~/Paperboat left behind: %v", err)
	}

	if err := os.MkdirAll(filepath.Join(inbox, "from-laptop"), 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(inbox, "from-laptop", "report.pdf")
	if err := os.WriteFile(file, []byte("user data"), 0o600); err != nil {
		t.Fatal(err)
	}
	kept := Settle([]string{inbox})
	if len(kept) != 1 || kept[0] != inbox {
		t.Fatalf("Inbox with a user file not reported as kept: %v", kept)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("user file removed: %v", err)
	}
	if kept := Settle([]string{filepath.Join(home, "missing")}); len(kept) != 0 {
		t.Fatalf("missing Inbox reported: %v", kept)
	}
}

// The folder around the Inbox is the user's: an empty Downloads stays.
func TestUninstallLeavesDownloads(t *testing.T) {
	inbox := filepath.Join(t.TempDir(), "Downloads", "Paperboat")
	if err := os.MkdirAll(inbox, 0o700); err != nil {
		t.Fatal(err)
	}
	if kept := Settle([]string{inbox}); len(kept) != 0 {
		t.Fatalf("empty Inbox kept: %v", kept)
	}
	if _, err := os.Stat(filepath.Dir(inbox)); err != nil {
		t.Fatalf("Downloads: %v", err)
	}
	if _, err := os.Stat(inbox); !os.IsNotExist(err) {
		t.Fatalf("empty Inbox left behind: %v", err)
	}
}

// Each kind of non-user file is removed with the Inbox; each kind of user file keeps it (coordinator list 2026-12-01).
// The Inbox's own names are its own in the top folder only: deeper, inside something received, they are the user's.
func TestInboxRuleClassifiesEachKindOfFile(t *testing.T) {
	system := []string{".DS_Store", "._report.pdf", ".localized", "Icon\r", "desktop.ini", "Thumbs.db"}
	own := []string{".paperboat-receipts.json", ".paperboat-receipts.lock", ".paperboat-transfer-transfer_0f8e2c1a-9b3d-4e5f-a617-28394a5b6c7d.part", "..paperboat-receipts.json5577006791947779410", ".paperboat-0123456789abcdef0123456789abcdef", ".paperboat-inbox-probe-123", ".paperboat-delivery-0123456789abcdef", ".paperboat-receipts.json.rejected-1733035200000000000"}
	settle := func(name string) (kept []string, inbox string) {
		t.Helper()
		inbox = filepath.Join(t.TempDir(), "Paperboat", "Inbox")
		path := filepath.Join(inbox, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return Settle([]string{inbox}), inbox
	}
	clutter := append([]string{".paperboat-unpack-transfer_0f8e2c1a-9b3d-4e5f-a617-28394a5b6c7d/notes.txt",
		".transfer_0f8e2c1a-9b3d-4e5f-a617-28394a5b6c7d.publish/notes.txt", ".pb-folder-0123456789abcdef/notes.txt"}, own...)
	for _, name := range system {
		if name == "Icon\r" && runtime.GOOS == "windows" {
			continue // not a valid Windows file name
		}
		clutter = append(clutter, "sub/"+name)
	}
	for _, name := range clutter {
		kept, inbox := settle(name)
		if len(kept) != 0 {
			t.Fatalf("%q kept the Inbox", name)
		}
		if _, err := os.Stat(inbox); !os.IsNotExist(err) {
			t.Fatalf("%q: Inbox not removed: %v", name, err)
		}
	}
	user := []string{"notes.txt", ".env", ".bashrc", "Icon", ".paperboat-inbox-probe-notes", ".paperboat-delivery-notes.txt", ".paperboat-transfer-x.part", ".paperboat-transfer-transfer_0f8e2c1a-9b3d-4e5f-a617-28394a5b6c7d.part.txt", "sub/.env"}
	for _, name := range own {
		user = append(user, "sub/"+name)
	}
	for _, name := range user {
		if kept, _ := settle(name); len(kept) != 1 {
			t.Fatalf("user file %q did not keep the Inbox", name)
		}
	}
}

// Kept names the Inbox Settle would keep and deletes nothing, not even an empty one.
func TestKeptNamesAnInboxWithFilesAndDeletesNothing(t *testing.T) {
	home := t.TempDir()
	full, empty := filepath.Join(home, "a", "Paperboat", "Inbox"), filepath.Join(home, "b", "Paperboat", "Inbox")
	for _, directory := range []string{full, empty} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(full, "report.pdf"), []byte("user data"), 0o600); err != nil {
		t.Fatal(err)
	}
	kept := Kept([]string{full, empty, filepath.Join(home, "missing")})
	if len(kept) != 1 || kept[0] != full {
		t.Fatalf("kept %v", kept)
	}
	if _, err := os.Stat(empty); err != nil {
		t.Fatalf("Kept removed an empty Inbox: %v", err)
	}
}
