package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// TestMain keeps the default config and credential paths (statedir) inside a per-process test root.
func TestMain(m *testing.M) {
	platformTestSetup()
	// Inline of the deleted localtestroot.Isolate: point EnvName at a private
	// per-process directory (re-executed helpers inherit the variable).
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
	shorttemp.MarkSharedLocalRoot(dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
