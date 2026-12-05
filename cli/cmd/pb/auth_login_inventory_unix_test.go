//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

type loginInventorySource func(context.Context) ([]api.UserMachine, error)

func (f loginInventorySource) ListUserMachines(ctx context.Context) ([]api.UserMachine, error) {
	return f(ctx)
}

func TestBrowserLoginRefreshesSignedOutDaemonBeforeSuccess(t *testing.T) {
	for _, recoverRotation := range []bool{false, true} {
		name := "normal"
		if recoverRotation {
			name = "rotated-session-recovery"
		}
		t.Run(name, func(t *testing.T) {
			var backend *httptest.Server
			backend = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/auth/device/authorize":
					writeAPIData(t, w, map[string]any{"device_code": base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)), "user_code": "ABCD-EFGH", "verification_uri": backend.URL + "/cli/authorize", "verification_uri_complete": backend.URL + "/cli/authorize?code=ABCD-EFGH", "expires_in": 600, "interval": 1})
				case "/v1/auth/device/token":
					writeAPIData(t, w, map[string]any{"access_token": "test-access", "refresh_token": "test-refresh", "token_type": "Bearer", "expires_in": 3600, "cli_client_session_id": "cls_inventory"})
				case "/v1/me":
					writeAPIData(t, w, map[string]string{"id": "usr_browser", "email": "browser@example.test", "status": "active"})
				case "/v1/e2ee/bootstrap":
					acceptBrowserPeerEnrollment(t, w, r, "usr_browser", "cls_inventory")
				case "/v1/machines/machine_login": // login's removal check: still on the account
					writeAPIData(t, w, map[string]any{"id": "machine_login"})
				default:
					t.Errorf("unexpected endpoint %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer backend.Close()
			configPath, profiles := browserLoginFixture(t, backend.URL)
			root := commandRuntimeTestRoot(t)
			t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", filepath.Join(root, "identity"))
			state, err := runtimeIdentityStore()
			if err != nil {
				t.Fatal(err)
			}
			key := state.Current()
			if err = state.SaveRegistration(identity.Registration{ServerURL: backend.URL, MachineID: "machine_login", EnvironmentID: "machine_login", PublicKeyID: key.ID, PublicIdentityKey: base64.RawURLEncoding.EncodeToString(key.Public()), InboxPath: root, InstallationGeneration: 1, UpdatedAt: time.Now().UTC()}); err != nil {
				t.Fatal(err)
			}
			paths := localapi.Paths{StateRoot: root, RuntimeRoot: root, SocketPath: filepath.Join(root, "api.sock"), LockPath: filepath.Join(root, "daemon.lock")}
			var failRefresh atomic.Bool
			failRefresh.Store(recoverRotation)
			ctx, cancel := context.WithCancel(t.Context())
			ctx = withAuthDependencies(ctx, func(d *authDependencies) { d.httpClient = backend.Client })
			ctx = withHostDependencies(ctx, func(d *hostDependencies) { d.daemonPaths = func() (localapi.Paths, error) { return paths, nil } })
			done := make(chan error, 1)
			go func() {
				done <- localdaemon.Run(ctx, localdaemon.DaemonConfig{Paths: paths, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), RefreshInterval: time.Hour, Source: loginInventorySource(func(context.Context) ([]api.UserMachine, error) {
					_, e := profiles.Load(backend.URL)
					if e == nil && failRefresh.Load() {
						return nil, errors.New("inventory temporarily unavailable")
					}
					return nil, e
				})})
			}()
			t.Cleanup(func() {
				cancel()
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					t.Error("daemon did not stop")
				}
			})
			waitForCommandSocket(t, paths.SocketPath)
			client, err := localapi.NewClient(paths.SocketPath, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(2 * time.Second)
			for {
				snapshot, e := client.Snapshot(ctx)
				if e == nil && snapshot.DaemonState == "awaiting_enrollment" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("signed-out daemon not ready: %v", e)
				}
				time.Sleep(time.Millisecond)
			}
			if recoverRotation {
				if _, err := runBrowserLogin(t, ctx, configPath, "login", "--no-browser", "--json"); err == nil {
					t.Fatal("login succeeded while daemon refresh failed")
				}
				if err := profiles.WithBrowserLogin(backend.URL, func(state *config.BrowserLoginState, _ func() error) error {
					if state.Profile == nil || state.Profile.CLIClientSessionID != "cls_inventory" {
						t.Error("approved session recovery was not retained")
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				_, err := profiles.CredentialWithRefresh(backend.URL, 2*time.Hour, func(config.Credential, string) (config.Credential, string, error) {
					return config.Credential{AccessToken: "rotated-access", RefreshToken: "rotated-refresh", TokenType: "Bearer", ExpiresAt: time.Now().Add(2 * time.Hour)}, "cls_inventory", nil
				})
				if err != nil {
					t.Fatal(err)
				}
				failRefresh.Store(false)
			}
			if _, err = runBrowserLogin(t, ctx, configPath, "login", "--no-browser", "--json"); err != nil {
				t.Fatal(err)
			}
			snapshot, err := client.Snapshot(ctx)
			if err != nil || snapshot.DaemonState != "ready" {
				t.Fatalf("login returned before inventory activation: state=%s err=%v", snapshot.DaemonState, err)
			}
			if recoverRotation {
				credential, err := profiles.CredentialFor(backend.URL)
				if err != nil {
					t.Fatal(err)
				}
				if credential.AccessToken != "rotated-access" || credential.RefreshToken != "rotated-refresh" {
					t.Fatal("login recovery rolled back the active session's rotated credentials")
				}
				if err := profiles.WithBrowserLogin(backend.URL, func(state *config.BrowserLoginState, _ func() error) error {
					if state.DeviceCode != "" {
						t.Error("successful recovery retained pending approval")
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
		})
	}

}
