//go:build linux || darwin

package main

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

// F19-07: a new sign-in restarts the daemon through the service (as pairing does), never a stop that the following
// check-only install step leaves stopped.
func TestNewSignInRestartsTheDaemonService(t *testing.T) {
	oldReplace, oldStop, oldInspect := replaceDaemonForSignIn, stopDaemonForNewSignIn, inspectDaemonForSignIn
	t.Cleanup(func() {
		replaceDaemonForSignIn, stopDaemonForNewSignIn, inspectDaemonForSignIn = oldReplace, oldStop, oldInspect
	})
	state := localdaemon.ServiceState{Installed: true, Running: true}
	inspectDaemonForSignIn = func(context.Context, string) (localdaemon.ServiceState, error) { return state, nil }
	stops := 0
	stopDaemonForNewSignIn = func(context.Context) error { stops++; return nil }
	cfg := &config.Config{ServerURL: "https://api.example.test"}
	var versions []string
	answer := error(nil)
	replaceDaemonForSignIn = func(_ context.Context, executable, _, server, version string) (func(context.Context) error, error) {
		if executable == "" || server != cfg.ServerURL {
			t.Fatalf("replace(%q, %q)", executable, server)
		}
		versions = append(versions, version)
		return func(context.Context) error { return nil }, answer
	}
	if err := restartDaemonForNewSignIn(context.Background(), cfg); err != nil || len(versions) != 1 || versions[0] != "" || stops != 0 {
		t.Fatalf("restart: err=%v versions=%q (want one restart binding the new sign-in)", err, versions)
	}
	answer = localdaemon.ErrSystemServiceMissing
	if err := restartDaemonForNewSignIn(context.Background(), cfg); err != nil {
		t.Fatalf("no service is not an error here: %v", err)
	}
	answer = errors.New("restart failed")
	if err := restartDaemonForNewSignIn(context.Background(), cfg); !errors.Is(err, answer) || stops != 1 {
		t.Fatalf("restart failure: err=%v stops=%d (want the error and the old daemon stopped)", err, stops)
	}
	// A daemon the user stopped is not restarted (and not waited for): no old identity is serving.
	versions, state = nil, localdaemon.ServiceState{Installed: true}
	if err := restartDaemonForNewSignIn(context.Background(), cfg); err != nil || len(versions) != 0 {
		t.Fatalf("stopped daemon: err=%v restarts=%d", err, len(versions))
	}
}
