package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
)

// TestUnitTestsNeverReachTheRealStateRoot pins TestMain's isolation: the runtime state root (machine identity store,
// daemon snapshot) resolves inside the test's private directory on every platform, so a broken or real identity
// store in the account's own state directory cannot change a result. macOS once kept ~/Library/Application Support.
func TestUnitTestsNeverReachTheRealStateRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows isolates through localtestroot")
	}
	root, err := runtimeStateRoot()
	if err != nil {
		t.Fatal(err)
	}
	private, err := filepath.EvalSymlinks(testPrivateRoot)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Dir(filepath.Dir(root)))
	if err != nil {
		resolved = root
	}
	if !strings.HasPrefix(resolved+string(filepath.Separator), private+string(filepath.Separator)) {
		t.Fatalf("runtime state root %q is outside the test's private directory %q", root, private)
	}
	if direct, err := helperconfig.DefaultStateRoot(os.Getenv); err != nil || direct != root {
		t.Fatalf("DefaultStateRoot = %q, %v; want %q", direct, err, root)
	}
}
