package app

import (
	"context"
	"testing"
	"time"
)

func TestOperationalHealthWorkerCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- operationalHealthWorker(nil, nil)(ctx) }()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("health worker ignored cancellation")
	}
}
