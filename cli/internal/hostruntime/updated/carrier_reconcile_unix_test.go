//go:build linux || darwin

package updated

import (
	"context"
	"testing"
	"time"
)

// The carrier pass runs at start and ends with its context: nothing leaks after stop.
func TestCarrierReconcileRunsAndStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	called := make(chan struct{}, 1)
	exited := make(chan struct{})
	stop := startCarrierReconcile(ctx, func(ctx context.Context) error {
		select {
		case called <- struct{}{}:
		default:
		}
		<-ctx.Done()
		close(exited)
		return ctx.Err()
	})
	select {
	case <-called:
	case <-time.After(time.Second):
		t.Fatal("the carrier pass did not run")
	}
	cancel()
	stop()
	select {
	case <-exited:
	default:
		t.Fatal("the carrier pass leaked after stop")
	}
}
