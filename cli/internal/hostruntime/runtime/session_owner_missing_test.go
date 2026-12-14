//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"

	runtimeconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// With no sessions owner of this build running (it crashed, or paperboatd has not started it yet), the host child
// starts one itself (pb daemon __sessions, detached) and says so when that fails, naming the repair (GO-4E).
func TestMissingSessionsOwnerIsStartedByTheHostChild(t *testing.T) {
	t.Setenv(localtestroot.EnvName, t.TempDir())
	startFailed := errors.New("start refused")
	calls := 0
	old := StartSessionsOwner
	StartSessionsOwner = func(context.Context) error { calls++; return startFailed }
	defer func() { StartSessionsOwner = old }()
	_, err := productionSessionOwners(t.Context(), runtimeconfig.Config{StateRoot: statedir.RuntimeDir()}, func(string) string { return "" })
	if calls != 1 || !errors.Is(err, startFailed) || !strings.Contains(err.Error(), "sessions process") || !strings.Contains(err.Error(), "pb doctor --repair") {
		t.Fatalf("calls = %d, err = %v", calls, err)
	}
}
