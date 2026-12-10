package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// TestUnitTestsNeverReachTheRealStateRoot pins TestMain's isolation: the runtime state root (machine identity store,
// daemon snapshot) resolves inside the test-only local root (statedir follows localtestroot in a test binary), so
// a broken or real identity store on the machine cannot change a result.
func TestUnitTestsNeverReachTheRealStateRoot(t *testing.T) {
	root, err := runtimeStateRoot()
	if err != nil {
		t.Fatal(err)
	}
	private := localtestroot.Root()
	if private == "" || !strings.HasPrefix(root+string(filepath.Separator), private+string(filepath.Separator)) {
		t.Fatalf("runtime state root %q is outside the test's private directory %q", root, private)
	}
	if direct, err := helperconfig.DefaultStateRoot(os.Getenv); err != nil || direct != root {
		t.Fatalf("DefaultStateRoot = %q, %v; want %q", direct, err, root)
	}
}
