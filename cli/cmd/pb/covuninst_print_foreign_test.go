package main

import (
	"bytes"
	"path/filepath"
	"testing"
)

// Nothing was left behind, so nothing is printed: no header promising a list that never comes.
func TestCovUninstPrintForeignPathsEmptyPrintsNothing(t *testing.T) {
	var out bytes.Buffer
	printForeignPaths(&out, nil)
	if out.Len() != 0 {
		t.Fatalf("printForeignPaths with no paths printed %q, want nothing", out.String())
	}
	var empty bytes.Buffer
	printForeignPaths(&empty, []string{})
	if empty.Len() != 0 {
		t.Fatalf("printForeignPaths with an empty list printed %q, want nothing", empty.String())
	}
}

// The user is told exactly which of their files were kept, and why, in the order given.
func TestCovUninstPrintForeignPathsListsEveryPathInOrder(t *testing.T) {
	first := filepath.Join("home", "user", "mine.key")
	second := filepath.Join("home", "user", "notes", "todo.txt")
	var out bytes.Buffer
	printForeignPaths(&out, []string{first, second})
	want := "Left in place, because Paperboat did not create them:\n  " + first + "\n  " + second + "\n"
	if out.String() != want {
		t.Fatalf("printForeignPaths printed %q, want %q", out.String(), want)
	}
}
