package daemoncmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// TestMain keeps every test (and re-executed helper) off an installed Paperboat's state and pipes.
func TestMain(m *testing.M) {
	// Inline of the deleted localtestroot.Isolate.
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
	// Tests never reach a real paperboatd on the machine running them: tests that cover it stub these.
	offline := func(context.Context, adminapi.Request) (adminapi.Response, error) {
		return adminapi.Response{}, adminapi.ErrUnavailable
	}
	adminCall, adminDo = offline, offline
	startStoppedUnit = func(context.Context) error { return nil }
	// CI runs in containers without systemd; tests choose the container branches themselves.
	hostruntimecmd.NoSystemd = func() bool { return false }
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
