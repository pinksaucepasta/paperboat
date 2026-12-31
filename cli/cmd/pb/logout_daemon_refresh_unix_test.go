//go:build darwin || linux

package main

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// pb logout must make the running daemon refresh, after the credentials are gone: otherwise the updater's baseline
// sees a signed-in machine and rolls the new version back as worse when it reports signed out.
func TestLogoutMakesTheDaemonReportTheSignOut(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":{}}`)
	}))
	defer server.Close()
	dir := t.TempDir()
	cfgPath := dir + "/config.json"
	writeTestProfile(t, dir, cfgPath, server.URL)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	store, err := config.ProfileStoreFor(cfg)
	if err != nil {
		t.Fatal(err)
	}

	socket := filepath.Join(commandRuntimeTestRoot(t), "api.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var refreshedSignedOut atomic.Bool
	daemon := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/inventory/refresh" {
			_, loadErr := store.Load(server.URL)
			refreshedSignedOut.Store(errors.Is(loadErr, config.ErrNoCredentials))
		}
		// What a signed-out daemon answers (localapi refreshInventory): logout must not report it.
		w.Header().Set("X-Paperboat-Protocol", localapi.ProtocolV1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"code":"`+localapi.AuthenticationRequiredCode+`","message":"this machine is signed out of Paperboat"}}`)
	}))
	_ = daemon.Listener.Close()
	daemon.Listener = listener
	daemon.Start()
	t.Cleanup(daemon.Close)

	set := flag.NewFlagSet("logout", flag.ContinueOnError)
	set.Bool("json", false, "")
	action := command.NewContext(set, strings.NewReader(""))
	action.Context = withHostDependencies(t.Context(), func(d *hostDependencies) {
		d.daemonPaths = func() (localapi.Paths, error) { return localapi.Paths{SocketPath: socket}, nil }
	})
	var stdout, stderr bytes.Buffer
	action.Writer, action.ErrWriter = &stdout, &stderr
	if err := authLogoutSessions(action, cfg, store, nil); err != nil {
		t.Fatal(err)
	}
	if !refreshedSignedOut.Load() {
		t.Fatal("pb logout did not ask the running daemon to refresh after removing the credentials")
	}
	if stdout.String() != "Signed out\n" || stderr.Len() != 0 {
		t.Fatalf("logout output %q / %q", stdout.String(), stderr.String())
	}
}
