//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A symlink in the Inbox is the user's: it keeps the Inbox, and its target is never followed or touched.
func TestInboxSymlinkKeepsTheInbox(t *testing.T) {
	home := t.TempDir()
	inbox := filepath.Join(home, "Paperboat", "Inbox")
	if err := os.MkdirAll(inbox, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "elsewhere")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(inbox, "link")); err != nil {
		t.Fatal(err)
	}
	if kept := settleInboxes([]string{inbox}); len(kept) != 1 {
		t.Fatal("a symlink did not keep the Inbox")
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("symlink target touched: %v", err)
	}
}
