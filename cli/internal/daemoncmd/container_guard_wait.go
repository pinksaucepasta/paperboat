package daemoncmd

import (
	"context"
	"time"
)

// containerGuardWait bounds how long the container daemon waits for the machine guard its supervisor started at
// the same time: a pb login right after `docker run` must not fail because the guard is still opening its socket.
const containerGuardWait = 20 * time.Second

// awaitContainerGuard dials the guard until it answers, wait passes or ctx ends, and returns the last error.
func awaitContainerGuard(ctx context.Context, wait time.Duration, connect func(context.Context) (guardedNameClient, error)) (guardedNameClient, error) {
	deadline := time.Now().Add(wait)
	for {
		client, err := connect(ctx)
		if err == nil || ctx.Err() != nil || time.Now().After(deadline) {
			return client, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(250 * time.Millisecond):
		}
	}
}
