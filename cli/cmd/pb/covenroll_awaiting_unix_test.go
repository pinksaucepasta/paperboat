//go:build unix

package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

func covEnrollAwaitingContext(ctx context.Context, paths localapi.Paths, err error) context.Context {
	return withHostDependencies(ctx, func(d *hostDependencies) {
		d.daemonPaths = func() (localapi.Paths, error) { return paths, err }
	})
}

func covEnrollServeSnapshot(t *testing.T, socket string, source localapi.SnapshotSource) {
	t.Helper()
	config, err := commandLocalAPIServerConfig(socket, source)
	if err != nil {
		t.Fatal(err)
	}
	server, err := localapi.NewServer(config)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	waitForCommandSocket(t, socket)
	t.Cleanup(func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("snapshot server: %v", err)
		}
	})
}

// Only a daemon snapshot that says awaiting_enrollment counts: every read failure (paths, an unusable socket
// path, a missing daemon, an unavailable snapshot) reads as not awaiting, never as awaiting.
func TestCovEnrollLocalDaemonAwaitingEnrollmentReadsSnapshot(t *testing.T) {
	root := commandRuntimeTestRoot(t)
	socket := filepath.Join(root, "d.sock")
	initial := localapi.Snapshot{
		Schema:        localapi.SnapshotSchemaV1,
		Generation:    1,
		ObservedAt:    time.Now().UTC(),
		DaemonState:   "awaiting_enrollment",
		DaemonVersion: "dev",
	}
	store, err := localapi.NewSnapshotStore(&initial)
	if err != nil {
		t.Fatal(err)
	}
	covEnrollServeSnapshot(t, socket, store)
	awaiting := func(paths localapi.Paths, err error) bool {
		return localDaemonAwaitingEnrollment(covEnrollAwaitingContext(t.Context(), paths, err))
	}
	if awaiting(localapi.Paths{SocketPath: socket}, errors.New("paths unavailable")) {
		t.Fatal("a daemonPaths error was read as awaiting enrollment")
	}
	if awaiting(localapi.Paths{SocketPath: "relative.sock"}, nil) {
		t.Fatal("an unusable socket path was read as awaiting enrollment")
	}
	if awaiting(localapi.Paths{SocketPath: filepath.Join(root, "missing.sock")}, nil) {
		t.Fatal("a missing daemon was read as awaiting enrollment")
	}
	if !awaiting(localapi.Paths{SocketPath: socket}, nil) {
		t.Fatal("an awaiting_enrollment snapshot was not reported")
	}
	ready := initial
	ready.Generation = 2
	ready.DaemonState = "ready"
	ready.ObservedAt = time.Now().UTC()
	if _, err := store.Publish(ready); err != nil {
		t.Fatal(err)
	}
	if awaiting(localapi.Paths{SocketPath: socket}, nil) {
		t.Fatal("a ready snapshot was reported as awaiting enrollment")
	}
	emptyStore, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	emptySocket := filepath.Join(root, "empty.sock")
	covEnrollServeSnapshot(t, emptySocket, emptyStore)
	if awaiting(localapi.Paths{SocketPath: emptySocket}, nil) {
		t.Fatal("an unavailable snapshot was read as awaiting enrollment")
	}
}
