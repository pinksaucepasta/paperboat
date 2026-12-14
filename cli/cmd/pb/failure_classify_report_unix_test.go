//go:build !windows

package main

import (
	"fmt"
	"os/exec"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// GO-Z: the real client's error for a socket that does not exist.
func TestARealMissingDaemonSocketIsOperational(t *testing.T) {
	client, err := localapi.NewClient("/nonexistent-pb-test/paperboat.sock", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Snapshot(t.Context())
	if err == nil {
		t.Fatal("snapshot succeeded without a daemon")
	}
	if kind := classifyCommandFailure(err).kind; kind != commandOperational {
		t.Fatalf("kind = %v, want commandOperational for %v", kind, err)
	}
}

// A helper process the system killed by a signal is operational; one that exited with a status is still ours to explain.
func TestSignalKilledHelperProcessIsOperational(t *testing.T) {
	killed := exec.Command("sh", "-c", "kill -KILL $$")
	failed := exec.Command("sh", "-c", "exit 3")
	for command, want := range map[*exec.Cmd]commandFailureKind{killed: commandOperational, failed: commandUnexpected} {
		err := command.Run()
		if kind := classifyCommandFailure(fmt.Errorf("guard: %w", err)).kind; kind != want {
			t.Fatalf("%v: kind = %v, want %v", err, kind, want)
		}
	}
}
