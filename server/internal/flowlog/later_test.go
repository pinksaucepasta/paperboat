package flowlog

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

func TestLaterDoesNotBlockOrFailWhenWriteFailsOrQueueIsFull(t *testing.T) {
	s := New(nil, config.Default().Business)

	// A failing write neither fails nor blocks the caller, and is counted as dropped.
	ran := make(chan struct{})
	s.Later(context.Background(), "http_machines", func(context.Context) error {
		close(ran)
		return errors.New("boom")
	})
	<-ran
	s.Wait()
	if got := s.dropped.Load(); got != 1 {
		t.Fatalf("dropped after failing write = %d, want 1", got)
	}

	// A full queue drops immediately without blocking the caller.
	block := make(chan struct{})
	entered := make(chan struct{}, maxPendingWrites)
	for range maxPendingWrites {
		s.Later(context.Background(), "http_machines", func(context.Context) error {
			entered <- struct{}{}
			<-block
			return nil
		})
	}
	for range maxPendingWrites {
		<-entered
	}
	done := make(chan struct{})
	go func() {
		s.Later(context.Background(), "http_machines", func(context.Context) error {
			t.Error("overflow write ran while queue was full")
			return nil
		})
		close(done)
	}()
	<-done
	if got := s.dropped.Load(); got != 2 {
		t.Fatalf("dropped after full queue = %d, want 2", got)
	}
	close(block)
	s.Wait()
}
