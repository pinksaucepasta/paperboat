package main

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

// The node waits for the server's first word, and a part that fails is started again without the other one noticing.
func TestServerAndNodeStopAndStartApart(t *testing.T) {
	previous := partRetry
	partRetry = 30 * time.Millisecond
	t.Cleanup(func() { partRetry = previous })
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var servers, nodes, seen atomic.Int32
	ready := make(chan struct{})
	server := func() error {
		if servers.Add(1) < 3 {
			return errors.New("stopped")
		}
		<-ready
		at, _ := time.Now().Add(time.Second).UTC().MarshalText()
		if err := containers.WritePrivateFile(filepath.Join(dir, "server", "status.json"), []byte(`{"state":"ready","at":"`+string(at)+`"}`)); err != nil {
			t.Error(err)
		}
		<-ctx.Done()
		return nil
	}
	node := func() error { nodes.Add(1); <-ctx.Done(); return nil }
	done := make(chan error, 1)
	go func() {
		done <- serveBoth(ctx, dir, io.Discard, func(context.Context, string, error) { seen.Add(1) }, server, node)
	}()
	wait := func(what string, ok func() bool) {
		t.Helper()
		for range 500 {
			if ok() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal(what)
	}
	wait("a server that stopped was not started again", func() bool { return servers.Load() == 3 })
	if nodes.Load() != 0 {
		t.Fatal("the node started before the server had")
	}
	close(ready)
	wait("the node did not start", func() bool { return nodes.Load() == 1 })
	if servers.Load() != 3 || seen.Load() != 2 {
		t.Fatalf("server started %d times, %d failures reported", servers.Load(), seen.Load())
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("a stop systemd asked for: %v", err)
	}
}
