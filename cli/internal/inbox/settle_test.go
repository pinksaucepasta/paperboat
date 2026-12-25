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
func TestInboxRuleClassifiesEachKindOfFile(t *testing.T) {
	clutter := []string{".DS_Store", "._report.pdf", ".localized", "Icon\r", "desktop.ini", "Thumbs.db", ".paperboat-receipts.json", ".paperboat-receipts.lock", ".paperboat-transfer-transfer_0f8e2c1a-9b3d-4e5f-a617-28394a5b6c7d.part", "..paperboat-receipts.json5577006791947779410", ".paperboat-0123456789abcdef0123456789abcdef", ".paperboat-inbox-probe-123", ".paperboat-delivery-0123456789abcdef", ".paperboat-receipts.json.rejected-1733035200000000000"}
	for _, name := range clutter {
		if name == "Icon\r" && runtime.GOOS == "windows" {
			continue // not a valid Windows file name
		}
		home := t.TempDir()
		inbox := filepath.Join(home, "Paperboat", "Inbox")
		if err := os.MkdirAll(filepath.Join(inbox, "sub"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(inbox, "sub", name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if kept := Settle([]string{inbox}); len(kept) != 0 {
			t.Fatalf("%q kept the Inbox", name)
		}
		if _, err := os.Stat(inbox); !os.IsNotExist(err) {
			t.Fatalf("%q: Inbox not removed: %v", name, err)
		}
	}
	for _, name := range []string{"notes.txt", ".env", ".bashrc", "Icon", ".paperboat-inbox-probe-notes", ".paperboat-delivery-notes.txt", ".paperboat-transfer-x.part", ".paperboat-transfer-transfer_0f8e2c1a-9b3d-4e5f-a617-28394a5b6c7d.part.txt"} {
		home := t.TempDir()
		inbox := filepath.Join(home, "Paperboat", "Inbox")
		if err := os.MkdirAll(inbox, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(inbox, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if kept := Settle([]string{inbox}); len(kept) != 1 {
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
