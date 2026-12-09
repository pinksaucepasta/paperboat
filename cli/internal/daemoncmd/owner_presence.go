package daemoncmd

import (
	"context"
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// OwnerStopped reports whether the owner took this machine offline (`pb service stop`), from paperboatd's status.
// Any failure to ask answers false: callers then behave as before.
func OwnerStopped(ctx context.Context) bool {
	// A wedged service must not hold up the command that asks (pb doctor runs this before its own budget).
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	status, err := AdminStatus(ctx)
	return err == nil && !status.Online
}

// UndoOwnerStop brings a machine its owner took offline back online (pb doctor --repair).
func UndoOwnerStop(ctx context.Context) error {
	_, err := adminDo(ctx, adminapi.Request{Op: adminapi.OpOnline})
	return err
}

// StopForNewSignIn restarts the host child after a sign-in changed the account or session: it binds the managed
// SSH identity at start. A service that is not running has nothing to restart.
func StopForNewSignIn(ctx context.Context) error {
	_, err := adminCall(ctx, adminapi.Request{Op: adminapi.OpRestartHost})
	if errors.Is(err, adminapi.ErrUnavailable) {
		return nil
	}
	return err
}
