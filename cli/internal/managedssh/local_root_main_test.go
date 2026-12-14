package managedssh

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// TestMain keeps every test (and re-executed helper) off an installed Paperboat's state and pipes.
// The deleted localtestroot.Isolate helper is inlined here: this package's tests
// are its only users in this file.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "pb-local-root-")
	if err != nil {
		panic(err)
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		panic(err)
	}
	dir = filepath.Clean(dir)
	if err := os.Setenv(localtestroot.EnvName, dir); err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir) //nolint:errcheck
	os.Exit(m.Run())
}
