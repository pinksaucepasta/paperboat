//go:build !windows

package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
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

// GO-46: the whole command. A captured setup failure leaves its record for pb doctor; a refusal leaves none.
func TestUpdateStatusRefusalIsNotCapturedAsASetupFailure(t *testing.T) {
	for _, test := range []struct {
		name     string
		socket   func() (string, error)
		captured bool
	}{
		{name: "updater restarting", socket: func() (string, error) { return filepath.Join(t.TempDir(), "missing.sock"), nil }},
		{name: "verification failed", socket: func() (string, error) { return "", hostinstall.ErrUpdateVerificationFailed }, captured: true},
	} {
		state := t.TempDir()
		ctx := withUpdateDependencies(t.Context(), func(deps *updateDependencies) { deps.socket = test.socket })
		ctx = withHostDependencies(ctx, func(deps *hostDependencies) {
			deps.daemonPaths = func() (localapi.Paths, error) {
				return localapi.Paths{StateRoot: state, SocketPath: filepath.Join(state, "d.sock")}, nil
			}
		})
		var stdout, stderr bytes.Buffer
		if code := run(context.WithoutCancel(ctx), []string{"--no-customization", "update", "status"}, &stdout, &stderr); code == 0 {
			t.Fatalf("%s: status succeeded: %q", test.name, stdout.String())
		}
		recorded := readSetupFailure(filepath.Join(state, "diagnostics")) != nil
		if recorded != test.captured {
			t.Fatalf("%s: captured = %v, want %v (%s)", test.name, recorded, test.captured, strings.TrimSpace(stderr.String()))
		}
	}
}
