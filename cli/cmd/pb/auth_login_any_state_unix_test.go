//go:build darwin || linux

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// pb login never depends on old local state and never stops to have the environment fixed (Tailscale model,
// user decision 12-07, oracle after a revoked machine and an incomplete reset): from every broken state it
// prints a new sign-in link.
func TestLoginPrintsSignInLinkFromAnyLocalState(t *testing.T) {
	code := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))
	states := map[string]func(t *testing.T, path string, store config.ProfileStore){
		"half reset: profile without secrets": func(t *testing.T, _ string, store config.ProfileStore) {
			if err := os.RemoveAll(filepath.Join(store.Path, "secrets")); err != nil {
				t.Fatal(err)
			}
		},
		"secret directory with the wrong mode": func(t *testing.T, _ string, store config.ProfileStore) {
			if err := os.Chmod(filepath.Join(store.Path, "secrets"), 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"damaged profile": func(t *testing.T, _ string, store config.ProfileStore) {
			files, _ := filepath.Glob(filepath.Join(store.Path, "profiles", "*.json"))
			if len(files) == 0 {
				t.Fatal("no profile written")
			}
			for _, file := range files {
				if err := os.WriteFile(file, []byte("{not json"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		},
		"secrets in a keyring locked over SSH": func(t *testing.T, path string, _ config.ProfileStore) {
			cfg, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Auth.AllowFileFallback = false
			if err := cfg.Save(); err != nil {
				t.Fatal(err)
			}
		},
		// Update matrix S5 follow_up: revoked and stopped, untouched since the revoke; the server rejects the session.
		"revoked on the server": func(*testing.T, string, config.ProfileStore) {},
	}
	for name, breakState := range states {
		t.Run(name, func(t *testing.T) {
			var srv *httptest.Server
			srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/auth/device/authorize":
					writeAPIData(t, w, map[string]any{"device_code": code, "user_code": "WXYZ-1234", "verification_uri": srv.URL + "/cli/authorize", "verification_uri_complete": srv.URL + "/cli/authorize?code=WXYZ-1234", "expires_in": 600, "interval": 1})
				case "/v1/auth/device/token":
					w.WriteHeader(400)
					json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "access_denied"}})
				case "/v1/auth/device/cancel", "/v1/auth/token/revoke":
					w.WriteHeader(204)
				case "/v1/me":
					w.WriteHeader(401)
					json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "unauthenticated"}})
				default:
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			path, store := browserLoginFixture(t, srv.URL)
			profile := config.Profile{Issuer: srv.URL, Account: config.Account{ID: "usr_old", Email: "old@example.test"}, CLIClientSessionID: "cls_old", AccessExpiresAt: time.Now().Add(time.Hour)}
			if err := store.Save(profile, config.Credential{AccessToken: "old-access", RefreshToken: "old-refresh", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
			breakState(t, path, store)
			ctx := loginDeviceContext(t, srv, func(d *authDependencies) {
				d.localMachineID = func(*config.Config) (string, error) { return "machine_old", nil }
				d.credentialStoreAvailable = func() bool { return false }
			})
			ctx = withHostDependencies(ctx, func(d *hostDependencies) { d.openBrowser = func(string) error { return nil } })
			out, _ := runBrowserLogin(t, ctx, path, "login", "--no-browser")
			if !strings.Contains(out, "/cli/authorize?code=WXYZ-1234") || strings.Contains(out, "Already signed in") {
				t.Fatalf("no sign-in link:\n%s", out)
			}
			if name == "secrets in a keyring locked over SSH" && !strings.Contains(out, "protected file store") {
				t.Fatalf("the switch to the file store was not named:\n%s", out)
			}
		})
	}
}

// pb setup on a signed-out computer (after pb reset, or revoked) signs in instead of stopping with
// "sign-in credentials are unavailable" (oracle 12-07, user decision).
func TestSetupSignedOutStartsSignIn(t *testing.T) {
	code := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{10}, 32))
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/device/authorize":
			writeAPIData(t, w, map[string]any{"device_code": code, "user_code": "SETU-P123", "verification_uri": srv.URL + "/cli/authorize", "verification_uri_complete": srv.URL + "/cli/authorize?code=SETU-P123", "expires_in": 600, "interval": 1})
		case "/v1/auth/device/token":
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "access_denied"}})
		case "/v1/auth/device/cancel":
			w.WriteHeader(204)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	path, _ := browserLoginFixture(t, srv.URL)
	ctx := loginDeviceContext(t, srv, nil)
	ctx = withHostDependencies(ctx, func(d *hostDependencies) { d.openBrowser = func(string) error { return nil } })
	ctx = withInstallDependencies(ctx, func(d *installDependencies) {
		d.setupBackend = func(*command.Context) (*api.Client, error) {
			return nil, &sessionauth.CredentialFailure{Cause: config.ErrNoCredentials}
		}
	})
	out, _ := runBrowserLogin(t, ctx, path, "setup")
	if !strings.Contains(out, "/cli/authorize?code=SETU-P123") || strings.Contains(out, "credentials are unavailable") {
		t.Fatalf("setup did not start a sign-in:\n%s", out)
	}
}

// Somebody who has to wait for an admin is told at once, not when the code runs out.
func TestLoginSaysThatAnAdminHasToApprove(t *testing.T) {
	code := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{11}, 32))
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/device/authorize":
			writeAPIData(t, w, map[string]any{"device_code": code, "user_code": "WAIT-P123", "verification_uri": srv.URL + "/cli/authorize", "verification_uri_complete": srv.URL + "/cli/authorize?code=WAIT-P123", "expires_in": 600, "interval": 1})
		case "/v1/auth/device/token":
			w.WriteHeader(403)
			json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "approval_pending"}})
		case "/v1/auth/device/cancel":
			w.WriteHeader(204)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	path, _ := browserLoginFixture(t, srv.URL)
	_, err := runBrowserLogin(t, loginDeviceContext(t, srv, nil), path, "login", "--no-browser")
	if err == nil || !strings.Contains(err.Error(), "Waiting for approval. An admin of this server has to let you in.") {
		t.Fatalf("login: %v", err)
	}
	if _, refused := boundedBrowserLoginFailure(err); !refused {
		t.Fatalf("not the failure of a refused sign-in: %#v", err)
	}
}
