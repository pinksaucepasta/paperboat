package tunnellease

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLazyLifecycleWaitsForLastStreamThenStopsIdleLease(t *testing.T) {
	now := time.Now().UTC()
	lifecycle := newLazyLifecycle(context.Background(), func() time.Time { return time.Now().UTC() }, 25*time.Millisecond, time.Hour, now.Add(time.Hour))
	streamCtx, closeStream := lifecycle.BeginStream(context.Background(), now.Add(time.Hour))
	select {
	case <-lifecycle.Done():
		t.Fatal("active stream did not hold lazy lease")
	case <-time.After(50 * time.Millisecond):
	}
	closeStream()
	select {
	case <-lifecycle.Done():
	case <-time.After(250 * time.Millisecond):
		t.Fatal("last stream close did not start idle cleanup")
	}
	if !errors.Is(streamCtx.Err(), context.Canceled) {
		t.Fatalf("stream context after close = %v", streamCtx.Err())
	}
}

func TestLazyLifecycleCapsStreamByAuthorization(t *testing.T) {
	now := time.Now().UTC()
	lifecycle := newLazyLifecycle(context.Background(), func() time.Time { return time.Now().UTC() }, time.Hour, time.Hour, now.Add(time.Hour))
	streamCtx, closeStream := lifecycle.BeginStream(context.Background(), now.Add(25*time.Millisecond))
	defer closeStream()
	select {
	case <-streamCtx.Done():
		if !errors.Is(streamCtx.Err(), context.DeadlineExceeded) {
			t.Fatalf("stream error = %v", streamCtx.Err())
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("authorization deadline did not cap stream")
	}
}
