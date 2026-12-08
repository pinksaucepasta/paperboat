package main

import (
	"bytes"
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func stubContainerGuard(t *testing.T, startingFor int32) *atomic.Int32 {
	t.Helper()
	calls := &atomic.Int32{}
	previous, previousWait := containerGuardStarting, localAccessStartWait
	containerGuardStarting = func() bool { return calls.Add(1) <= startingFor }
	t.Cleanup(func() { containerGuardStarting, localAccessStartWait = previous, previousWait })
	return calls
}

// pb login right after docker run shows the local access step while the container guard starts.
func TestLoginShowsLocalAccessStartWhileTheContainerGuardStarts(t *testing.T) {
	stubContainerGuard(t, 3)
	var out bytes.Buffer
	awaitContainerLocalAccess(context.Background(), &out, false)
	if !strings.Contains(out.String(), "Waiting for local access to start") {
		t.Fatalf("no local access step: %q", out.String())
	}
}

func TestLoginLocalAccessStepIsSilentInJSONAndWhenReady(t *testing.T) {
	stubContainerGuard(t, 3)
	var out bytes.Buffer
	awaitContainerLocalAccess(context.Background(), &out, true)
	if out.Len() != 0 {
		t.Fatalf("--json printed %q", out.String())
	}
	stubContainerGuard(t, 0)
	awaitContainerLocalAccess(context.Background(), &out, false)
	if out.Len() != 0 {
		t.Fatalf("a ready guard printed %q", out.String())
	}
}

func TestLoginLocalAccessWaitIsBounded(t *testing.T) {
	stubContainerGuard(t, 1<<30)
	localAccessStartWait = 300 * time.Millisecond
	started := time.Now()
	awaitContainerLocalAccess(context.Background(), &bytes.Buffer{}, false)
	if time.Since(started) > 3*time.Second {
		t.Fatalf("waited %s", time.Since(started))
	}
}
