package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The Inbox holds files people received: uninstall keeps it only when it has some, and removes an empty one.
func TestUninstallRemovesAnEmptyInboxAndKeepsOneWithFiles(t *testing.T) {
	home := t.TempDir()
	inbox := filepath.Join(home, "Paperboat", "Inbox")
	if err := os.MkdirAll(filepath.Join(inbox, "from-laptop"), 0o700); err != nil {
		t.Fatal(err)
	}
	if kept := settleInboxes([]string{inbox}); len(kept) != 0 {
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
	kept := settleInboxes([]string{inbox})
	if len(kept) != 1 || kept[0] != inbox {
		t.Fatalf("Inbox with a user file not reported as kept: %v", kept)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("user file removed: %v", err)
	}
	if kept := settleInboxes([]string{filepath.Join(home, "missing")}); len(kept) != 0 {
		t.Fatalf("missing Inbox reported: %v", kept)
	}
}
