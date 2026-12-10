//go:build darwin || linux

package localapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTelemetryRefreshRequiresOwnerAndEmptyMutation(t *testing.T) {
	reporter, set := daemonReporter(t)
	if !reporter.Enabled() {
		t.Fatal("test reporter should start enabled")
	}
	server, err := NewServer(ServerConfig{SocketPath: filepath.Join(localAPITestDir(t), "api.sock"), OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: &refreshingSnapshotSource{}, Authorize: func(Peer) bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, method, body string
		uid, status        int
		applied            bool
	}{
		{"read-authorized non-owner", http.MethodPost, "", os.Geteuid() + 1, http.StatusForbidden, false},
		{"read is not mutation", http.MethodGet, "", os.Geteuid(), http.StatusBadRequest, false},
		{"payload rejected", http.MethodPost, `{"telemetry":"on"}`, os.Geteuid(), http.StatusBadRequest, false},
		{"owner refresh", http.MethodPost, "", os.Geteuid(), http.StatusNoContent, true},
		{"root (sudo pb config set telemetry)", http.MethodPost, "", 0, http.StatusNoContent, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set("on")
			reporter.ApplyChoice()
			set("off")
			request := httptest.NewRequest(tc.method, "/v1/telemetry/refresh", strings.NewReader(tc.body))
			request = request.WithContext(context.WithValue(request.Context(), peerContextKey{}, Peer{UID: tc.uid}))
			response := httptest.NewRecorder()
			server.handler().ServeHTTP(response, request)
			if response.Code != tc.status {
				t.Fatalf("status=%d want=%d", response.Code, tc.status)
			}
			if reporter.Enabled() == tc.applied {
				t.Fatalf("reporter enabled=%v after the request, applied should be %v", reporter.Enabled(), tc.applied)
			}
		})
	}
}

// The client call reaches the daemon's reporter over the socket, both ways.
func TestClientRefreshTelemetryFlipsTheRunningReporter(t *testing.T) {
	reporter, set := daemonReporter(t)
	socket := filepath.Join(localAPITestDir(t), "api.sock")
	server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: &refreshingSnapshotSource{}, Authorize: func(Peer) bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	defer func() { cancel(); <-done }()
	waitForSocket(t, socket)
	client, err := NewClient(socket, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		value string
		want  bool
	}{{"off", false}, {"on", true}} {
		set(step.value)
		if err := client.RefreshTelemetry(ctx); err != nil {
			t.Fatal(err)
		}
		if reporter.Enabled() != step.want {
			t.Fatalf("after %q: enabled=%v, want %v", step.value, reporter.Enabled(), step.want)
		}
	}
}
