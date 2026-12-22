//go:build darwin || linux

package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

func TestRefreshLocalInventoryAsksTheDaemon(t *testing.T) {
	socket := filepath.Join(commandRuntimeTestRoot(t), "api.sock") // darwin caps unix socket paths at 104 bytes
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var refreshed, switched atomic.Bool
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refreshed.Store(r.Method == http.MethodPost && r.URL.Path == "/v1/inventory/refresh")
		switched.Store(r.Header.Get("X-Paperboat-Workspace-Changed") != "")
		w.Header().Set("X-Paperboat-Protocol", localapi.ProtocolV1)
		w.WriteHeader(http.StatusNoContent)
	}))
	_ = server.Listener.Close() // NewUnstartedServer opened its own TCP listener
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close) // Close waits for the connection goroutines, so none outlives the test
	ctx := withHostDependencies(t.Context(), func(d *hostDependencies) {
		d.daemonPaths = func() (localapi.Paths, error) { return localapi.Paths{SocketPath: socket}, nil }
	})
	if err := refreshLocalInventory(ctx); err != nil || !refreshed.Load() || switched.Load() {
		t.Fatalf("refresh err=%v asked=%v as a switch=%v", err, refreshed.Load(), switched.Load())
	}
	if err := applyLocalWorkspace(ctx); err != nil || !refreshed.Load() || !switched.Load() {
		t.Fatalf("switch err=%v asked=%v as a switch=%v", err, refreshed.Load(), switched.Load())
	}
}
