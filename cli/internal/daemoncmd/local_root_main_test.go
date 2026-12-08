package daemoncmd

import (
	"context"
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// TestMain keeps every test (and re-executed helper) off an installed Paperboat's state and pipes.
func TestMain(m *testing.M) {
	cleanup, err := localtestroot.Isolate()
	if err != nil {
		panic(err)
	}
	// Tests never reach a real hostd on the machine running them (a pool runner with Paperboat installed made
	// `service start` stop at the owner request): tests that cover it stub these.
	hostdOwnerControl = func(context.Context, string) (bool, error) { return false, errNoHostd }
	// CI runs in containers without systemd; tests choose the container branches themselves.
	hostruntimecmd.NoSystemd = func() bool { return false }
	code := m.Run()
	cleanup()
	os.Exit(code)
}
