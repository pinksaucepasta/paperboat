//go:build pbe2efault

package hostruntimecmd

import (
	"context"
	"io"
	"testing"
	"time"
)

// The fault must fire before "ready": exit at once; degraded alive until paperboatd closes the pipe; late after a delay.
func TestE2EHostChildFaultModes(t *testing.T) {
	old := e2eHostdFaultMode
	t.Cleanup(func() { e2eHostdFaultMode = old })

	e2eHostdFaultMode = ""
	if err := E2EHostChildFault(context.Background(), nil); err != nil {
		t.Fatalf("no mode: %v", err)
	}
	e2eHostdFaultMode = "exit"
	if err := E2EHostChildFault(context.Background(), nil); err == nil {
		t.Fatal("exit mode did not fail")
	}
	e2eHostdFaultMode = "degraded"
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- E2EHostChildFault(context.Background(), reader) }()
	select {
	case <-done:
		t.Fatal("degraded mode returned while the supervisor pipe was open")
	case <-time.After(100 * time.Millisecond):
	}
	_ = writer.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("degraded mode ended without an error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("degraded mode did not end at pipe EOF")
	}
}
