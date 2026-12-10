//go:build windows

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"
	"time"
)

// The worker's activation wait on the borrowed control pipe ends with the caller's cancellation cause, and leaves
// the pipe usable: a later wait on the same pipe still reads the activation line.
func TestWindowsWorkerActivationBorrowedPipeCancellationAndRecovery(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	ctx, cancel := context.WithCancelCause(context.Background())
	cause := errors.New("private activation cancellation")
	cancel(cause)
	if _, err := awaitWindowsWorkerActivation(ctx, reader); !errors.Is(err, context.Canceled) || !errors.Is(err, cause) {
		t.Fatalf("cancellation cause lost: %T", err)
	}
	sent := make(chan error, 1)
	go func() { _, err := io.WriteString(writer, "activate\n"); sent <- err }()
	recoveryCtx, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if unbound, err := awaitWindowsWorkerActivation(recoveryCtx, reader); err != nil || unbound {
		t.Fatalf("borrowed pipe recovery: unbound=%t %T", unbound, err)
	}
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
}
