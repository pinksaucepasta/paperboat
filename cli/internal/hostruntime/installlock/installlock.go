// Package installlock is the one machine-wide lock held by everything that replaces the installed pb, its install
// record or its service: pb install and pb uninstall (hostinstall) and paperboatd's updater (rootupdate). The
// operating system releases it when its holder dies, so a killed install never leaves it held.
package installlock

import (
	"context"
	"errors"
	"time"
)

// ErrBusy: another install, uninstall or update holds the lock. Nothing was changed.
var ErrBusy = errors.New("another Paperboat install or update is running on this computer; wait for it to finish, then run the command again")

const poll = 25 * time.Millisecond

// Try takes the lock, or returns ErrBusy at once: an install or uninstall refuses, its user reruns it.
func Try() (release func() error, err error) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return Wait(ctx)
}

// Wait takes the lock, waiting until ctx ends; then ErrBusy.
func Wait(ctx context.Context) (release func() error, err error) {
	for {
		if release, err = try(); err != nil || release != nil {
			return release, err
		}
		select {
		case <-ctx.Done():
			return nil, ErrBusy
		case <-time.After(poll):
		}
	}
}
