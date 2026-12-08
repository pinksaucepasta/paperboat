package daemoncmd

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A container daemon asked to refresh (pb login) right after start waits for the guard that is still starting.
func TestContainerDaemonWaitsForTheStartingGuard(t *testing.T) {
	attempts := 0
	want := &coordinatorNameClient{}
	client, err := awaitContainerGuard(t.Context(), 5*time.Second, func(context.Context) (guardedNameClient, error) {
		attempts++
		if attempts < 3 {
			return nil, errors.New("not_found")
		}
		return want, nil
	})
	if err != nil || client != want || attempts != 3 {
		t.Fatalf("client=%v err=%v attempts=%d", client, err, attempts)
	}
}

// The wait is bounded: a guard that never starts gives its error back.
func TestContainerDaemonGuardWaitIsBounded(t *testing.T) {
	started := time.Now()
	_, err := awaitContainerGuard(t.Context(), 300*time.Millisecond, func(context.Context) (guardedNameClient, error) {
		return nil, errors.New("not_found")
	})
	if err == nil || time.Since(started) > 3*time.Second {
		t.Fatalf("err=%v after %s", err, time.Since(started))
	}
}
