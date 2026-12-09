package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// P06-B B2: the server refuses to add an already registered machine to a recipe (409 recipe_machine_exists).
// pb setup shows that refusal itself, not "Machine setup did not finish... retry pb setup", and tells the pb pair
// that runs it, so pb pair can undo its sign-in.
func TestSetupShowsRecipeMachineExistsRefusal(t *testing.T) {
	root := commandRuntimeTestRoot(t)
	stateRoot := filepath.Join(root, "identity")
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", stateRoot)
	t.Setenv("XDG_RUNTIME_DIR", root)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/v1/machines/setup" {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"ok":false,"error":{"code":"recipe_machine_exists","message":"This machine is already registered in Paperboat; a recipe install only adds new machines. Run ` + "`pb uninstall`" + `, then the recipe install again."}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	ctx := withInstallDependencies(t.Context(), func(d *installDependencies) {
		d.setupPrerequisites = func(context.Context) (uint16, error) { return 0, nil }
		d.setupBackend = func(*command.Context) (*api.Client, error) {
			return api.New(server.URL, config.Credential{AccessToken: "fixture-token"}, server.Client()), nil
		}
	})
	outcome := &recipeSetupOutcome{}
	ctx = context.WithValue(ctx, recipeSetupOutcomeKey{}, outcome)
	configPath := filepath.Join(root, "config.json")
	writeTestProfile(t, root, configPath, server.URL)
	cmd := newRootCommand()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"--config", configPath, "setup", "--state-root", stateRoot, "--name", "studio"})
	err := cmd.ExecuteContext(ctx)
	message := userFacingError(err)
	if err == nil || !strings.Contains(message, "a recipe install only adds new machines") || strings.Contains(message, "retry `pb setup`") {
		t.Fatalf("setup failure shown as %q (%v)", message, err)
	}
	if !outcome.refused {
		t.Fatal("pb pair was not told about the recipe_machine_exists refusal")
	}
}

// After a final refusal of setup (recipe_machine_exists, recipe_full, machine_identity_conflict, …) pb pair puts
// back the sign-in and recipe key it replaced and revokes the refused recipe session: the next run must not say
// "already paired; nothing to do" (exit 0) for a machine that is not in the recipe. A failure that is not such a
// refusal (setup may have committed) keeps the recipe sign-in.
func TestRecipePairUndoesItsSignInWhenSetupIsRefused(t *testing.T) {
	for _, test := range []struct {
		name        string
		signedIn    bool
		existingKey bool
		refusal     *api.APIError
		revokeFails bool
	}{
		{"signed out, machine exists", false, false, &api.APIError{Status: 409, Code: "recipe_machine_exists"}, false},
		{"signed in elsewhere, recipe full", true, true, &api.APIError{Status: 409, Code: "recipe_full"}, false},
		{"signed out, identity conflict, server unreachable for revoke", false, true, &api.APIError{Status: 409, Code: "machine_identity_conflict"}, true},
		{"failure after setup", false, false, nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			token, err := recipe.NewToken("")
			if err != nil {
				t.Fatal(err)
			}
			sessions, revoked := 0, 0
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/auth/recipe-sessions":
					sessions++
					writeAPIData(t, w, map[string]any{"access_token": "rcp-access", "refresh_token": "rcp-refresh", "token_type": "Bearer", "expires_in": 3600, "cli_client_session_id": "cls_recipe",
						"recipe": map[string]any{"id": "rcp_1", "name": "ci", "revision": 1, "workspace": "personal", "recipe": map[string]any{}}})
				case "/v1/auth/token/revoke":
					if test.revokeFails {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					if r.Header.Get("Authorization") == "Bearer rcp-refresh" {
						revoked++
					}
					w.WriteHeader(http.StatusNoContent)
				case "/v1/me":
					writeAPIData(t, w, map[string]string{"id": "usr_recipe", "email": "ana@example.test", "status": "active"})
				case "/v1/e2ee/bootstrap":
					acceptBrowserPeerEnrollment(t, w, r, "usr_recipe", "cls_recipe")
				case "/v1/machines":
					writeAPIData(t, w, map[string]any{"items": []any{}, "pagination": map[string]any{"limit": 200, "offset": 0, "total": 0, "next_offset": nil}})
				case "/v1/teams":
					writeAPIData(t, w, []any{})
				default:
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			setups := 0
			ctx := withAuthDependencies(t.Context(), func(d *authDependencies) {
				d.httpClient = srv.Client
				d.credentialStoreAvailable = func() bool { return false }
				// Signed out: the machine is registered here (set up with pb up before). Signed in: this computer has no
				// registration yet, but the server knows its identity key (otherwise pb pair would stop at "already paired").
				d.localMachineID = func(*config.Config) (string, error) {
					if test.signedIn {
						return "", nil
					}
					return "machine_registered", nil
				}
				d.runRecipeSetup = func(c *command.Context, _ []string) int {
					setups++
					if test.refusal != nil && !recipeSetupRefused(c.Context, test.refusal) {
						t.Error("a final 4xx refusal was not reported as refused")
					}
					return 1
				}
				d.recipeInstallPreflight = func(context.Context) error { return nil }
			})
			path, store := browserLoginFixture(t, srv.URL)
			expires := time.Now().Add(time.Hour)
			previous := config.Credential{AccessToken: "old-access", RefreshToken: "old-refresh", ExpiresAt: expires}
			if test.signedIn {
				if err := store.Save(config.Profile{Issuer: srv.URL, CLIClientSessionID: "cls_old", Account: config.Account{ID: "usr_recipe"}, AccessExpiresAt: expires}, previous); err != nil {
					t.Fatal(err)
				}
			}
			cfg, _ := config.Load(path)
			keyPath := recipekey.Path(cfg.Path())
			if test.existingKey {
				if err := os.WriteFile(keyPath, []byte(`{"previous":"key"}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PB_RECIPE", "")
			runs := 2
			if test.refusal == nil {
				runs = 1
			}
			for run := 1; run <= runs; run++ {
				out, err := runBrowserLogin(t, ctx, path, "pair", token.String())
				var exit exitCodeError
				if !errors.As(err, &exit) || exit.code != 1 || strings.Contains(out, "already paired") || setups != run || sessions != run {
					t.Fatalf("run %d: err=%v out=%q setups=%d sessions=%d", run, err, out, setups, sessions)
				}
				store, _ := config.ProfileStoreFor(cfg)
				profile, loadErr := store.Load(srv.URL)
				key, keyErr := os.ReadFile(keyPath)
				if test.refusal == nil {
					if loadErr != nil || profile.CLIClientSessionID != "cls_recipe" || keyErr != nil || revoked != 0 {
						t.Fatalf("a failure that is not a refusal undid the pairing: %+v %v key %v revoked %d", profile, loadErr, keyErr, revoked)
					}
					continue
				}
				// Revoked now, so nothing stays queued for it; when the server cannot revoke it now, it stays queued.
				queued := false
				if pending, err := store.PendingRevocations(srv.URL); err != nil {
					t.Fatal(err)
				} else {
					for _, p := range pending {
						queued = queued || p.CLIClientSessionID == "cls_recipe"
					}
				}
				if test.revokeFails && (revoked != 0 || !queued) || !test.revokeFails && (revoked != run || queued) {
					t.Fatalf("run %d: refused recipe session revoked %d times, queued %v", run, revoked, queued)
				}
				if test.signedIn {
					credential, credErr := store.CredentialFor(srv.URL)
					if loadErr != nil || profile.CLIClientSessionID != "cls_old" || credErr != nil || credential.AccessToken != previous.AccessToken || credential.RefreshToken != previous.RefreshToken {
						t.Fatalf("run %d: previous sign-in not restored: %+v %v %v", run, profile, loadErr, credErr)
					}
					pending, err := store.PendingRevocations(srv.URL)
					if err != nil {
						t.Fatal(err)
					}
					for _, p := range pending {
						if p.CLIClientSessionID == "cls_old" {
							t.Fatalf("run %d: the restored session is queued for revocation", run)
						}
					}
				} else if !errors.Is(loadErr, config.ErrNoCredentials) {
					t.Fatalf("run %d: recipe sign-in kept after the refusal: %+v %v", run, profile, loadErr)
				}
				if test.existingKey && (keyErr != nil || string(key) != `{"previous":"key"}`) {
					t.Fatalf("run %d: previous recipe key not restored: %q %v", run, key, keyErr)
				}
				if !test.existingKey && !errors.Is(keyErr, os.ErrNotExist) {
					t.Fatalf("run %d: recipe key kept after the refusal: %v", run, keyErr)
				}
			}
		})
	}
}

// A recipe key that exists but cannot be read stops pb pair before it signs in, so an undo never deletes it.
func TestRecipePairStopsOnAnUnreadableRecipeKey(t *testing.T) {
	token, _ := recipe.NewToken("")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/recipe-sessions":
			writeAPIData(t, w, map[string]any{"access_token": "rcp-access", "refresh_token": "rcp-refresh", "token_type": "Bearer", "expires_in": 3600, "cli_client_session_id": "cls_recipe",
				"recipe": map[string]any{"id": "rcp_1", "name": "ci", "revision": 1, "workspace": "personal", "recipe": map[string]any{}}})
		case "/v1/me":
			writeAPIData(t, w, map[string]string{"id": "usr_recipe", "email": "ana@example.test", "status": "active"})
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	ctx := withAuthDependencies(t.Context(), func(d *authDependencies) {
		d.httpClient = srv.Client
		d.credentialStoreAvailable = func() bool { return false }
		d.localMachineID = func(*config.Config) (string, error) { return "machine_registered", nil }
		d.runRecipeSetup = func(*command.Context, []string) int { t.Error("setup ran"); return 1 }
		d.recipeInstallPreflight = func(context.Context) error { return nil }
	})
	path, store := browserLoginFixture(t, srv.URL)
	cfg, _ := config.Load(path)
	// A directory where the key file belongs: reading it fails with something other than not-exist.
	if err := os.MkdirAll(recipekey.Path(cfg.Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PB_RECIPE", "")
	if _, err := runBrowserLogin(t, ctx, path, "pair", token.String()); err == nil || !strings.Contains(err.Error(), "read the recipe key") {
		t.Fatalf("err=%v", err)
	}
	if _, err := store.Load(srv.URL); !errors.Is(err, config.ErrNoCredentials) {
		t.Fatalf("pb pair signed in before failing: %v", err)
	}
}
