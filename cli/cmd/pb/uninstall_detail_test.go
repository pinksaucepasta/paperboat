package main

import (
	"io/fs"
	"strings"
	"testing"
)

// A failed read or open during uninstall names that operation; only a failed removal says "Could not remove".
func TestUninstallDetailNamesTheFailedOperation(t *testing.T) {
	read := purgeIncompleteDetail(&fs.PathError{Op: "open", Path: "/opt/pb", Err: fs.ErrNotExist})
	if !strings.Contains(read, "Could not open /opt/pb") || strings.Contains(read, "remove") {
		t.Fatalf("a failed open: %q", read)
	}
	removal := purgeIncompleteDetail(&fs.PathError{Op: "remove", Path: "/opt/pb", Err: fs.ErrPermission})
	if !strings.Contains(removal, "Could not remove /opt/pb") {
		t.Fatalf("a failed removal: %q", removal)
	}
}
