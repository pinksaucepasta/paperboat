//go:build darwin || linux

package main

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

func configSetTelemetryOff(t *testing.T, socket string) (config string, output string) {
	t.Helper()
	config = filepath.Join(t.TempDir(), "config.json")
	ctx := withHostDependencies(t.Context(), func(d *hostDependencies) {
		d.daemonPaths = func() (localapi.Paths, error) { return localapi.Paths{SocketPath: socket}, nil }
	})
	var out bytes.Buffer
	root := newRootCommand()
	root.SetOut(&out)
	root.SetArgs([]string{"--config", config, "config", "set", "telemetry", "off"})
	if err := root.ExecuteContext(ctx); err != nil {
		t.Fatalf("pb config set telemetry off: %v", err)
	}
	return config, out.String()
}

// With no daemon running the setting is only saved: it is read at the daemon's next start, and nothing fails.
func TestConfigSetTelemetryWithoutADaemonStillSucceeds(t *testing.T) {
	config, output := configSetTelemetryOff(t, filepath.Join(commandRuntimeTestRoot(t), "absent.sock"))
	if output != config+"\n" {
		t.Fatalf("output=%q, want the config path", output)
	}
}

// With a daemon running, the change is sent to it at once.
func TestConfigSetTelemetryTellsTheRunningDaemon(t *testing.T) {
	socket := filepath.Join(commandRuntimeTestRoot(t), "api.sock") // darwin caps unix socket paths at 104 bytes
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var told atomic.Bool
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		told.Store(r.Method == http.MethodPost && r.URL.Path == "/v1/telemetry/refresh")
		w.Header().Set("X-Paperboat-Protocol", localapi.ProtocolV1)
		w.WriteHeader(http.StatusNoContent)
	}))
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	configSetTelemetryOff(t, socket)
	if !told.Load() {
		t.Fatal("the running daemon was not told")
	}
}
