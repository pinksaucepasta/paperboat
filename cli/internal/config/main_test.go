package config

import (
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// TestMain keeps the default config and credential paths (statedir) inside a per-process test root.
func TestMain(m *testing.M) {
	platformTestSetup()
	cleanup, err := localtestroot.Isolate()
	if err != nil {
		panic(err)
	}
	shorttemp.MarkSharedLocalRoot(localtestroot.Root())
	code := m.Run()
	cleanup()
	os.Exit(code)
}
