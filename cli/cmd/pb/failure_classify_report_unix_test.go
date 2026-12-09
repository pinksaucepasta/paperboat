//go:build !windows

package main

import (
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
