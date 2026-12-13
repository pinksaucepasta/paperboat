//go:build linux || darwin || windows

package hostruntimecmd

import (
	"context"
	"errors"
	"time"

	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// retiredExitGrace is how long a retired owner keeps answering before its process ends.
const retiredExitGrace = 2 * time.Second

func runIndependentSessions(ctx context.Context, d sessionowner.Descriptor, catalogRoot string, ready func() error, watchdog func() error, interval time.Duration) (resultErr error) {
	owner, err := hostruntime.NewIndependentSessionOwner(ctx, d, catalogRoot)
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		resultErr = errors.Join(resultErr, owner.Close(closeCtx))
	}()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { defer safego.Report(); done <- owner.Run(runCtx) }()
	defer func() { cancel(); resultErr = errors.Join(resultErr, <-done) }()
	select {
	case err := <-owner.Ready():
		if err != nil {
			return err
		}
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ready(); err != nil {
		return err
	}
	var ticks <-chan time.Time
	if interval > 0 {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		ticks = ticker.C
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-done:
			// Return the listener result through the deferred join exactly once.
			done <- err
			if err == nil {
				return sessionowner.ErrInvalid
			}
			return err
		case <-owner.Retired():
			// The retire call that closed this is still being answered: let it finish before the listener closes.
			select {
			case <-ctx.Done():
			case <-time.After(retiredExitGrace):
			}
			return nil
		case <-ticks:
			if err := watchdog(); err != nil {
				return err
			}
		}
	}
}
