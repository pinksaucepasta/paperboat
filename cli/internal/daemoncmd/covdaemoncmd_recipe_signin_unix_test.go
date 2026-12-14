//go:build linux || darwin

package daemoncmd

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
)

// The production sign-in makes the recipe session this config's sign-in in the file credential store (a service has
// no keyring session), and its undo revokes that session at the server, removes the recipe sign-in and puts back the
// allow-file-fallback flag and the saved config as they were before the pairing.
func TestCovDaemonCmdProductionRecipeEnrollStepsSignInAndUndoRestoreTheConfig(t *testing.T) {
	if runtime.GOOS == "linux" && config.CredentialStoreAvailable() {
		t.Skip("a usable OS credential store would take this sign-in out of the temp file store")
	}
	var mu sync.Mutex
	revoked := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/token/revoke":
			if r.Header.Get("Authorization") == "Bearer rcp-refresh" {
				mu.Lock()
				revoked++
				mu.Unlock()
			}
			w.WriteHeader(http.StatusNoContent)
		case "/v1/me":
			covDaemonCmdWriteData(t, w, map[string]string{"id": "usr_recipe", "email": "ana@example.test", "status": "active"})
		case "/v1/e2ee/bootstrap":
			covDaemonCmdAcceptPeerEnrollment(t, w, r)
		case "/v1/machines":
			covDaemonCmdWriteData(t, w, map[string]any{"items": []any{}, "pagination": map[string]any{"limit": 200, "offset": 0, "total": 0, "next_offset": nil}})
		case "/v1/teams":
			covDaemonCmdWriteData(t, w, []any{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	stateRoot := t.TempDir()
	// statedir.SetBaseForTest was deleted; the live test seam is
	// localtestroot.Root(), which statedir.Base()/RunDir() honour in test binaries.
	t.Setenv(localtestroot.EnvName, stateRoot)

	unusedLoader := func() (*config.Config, error) { return nil, errors.New("loadConfig is not used here") }
	steps := productionRecipeEnrollSteps(unusedLoader, "unused", stateRoot, io.Discard)
	cfg := recipeEnrollConfig(t)
	cfg.ServerURL = server.URL
	cfg.Auth.ProfileDir = filepath.Join(filepath.Dir(cfg.Path()), "profiles")
	session := clientapi.TokenSet{AccessToken: "rcp-access", RefreshToken: "rcp-refresh", TokenType: "Bearer", ExpiresIn: 3600, CLIClientSessionID: "cls_recipe"}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	undo, err := steps.signIn(ctx, cfg, session)
	if err != nil {
		t.Fatalf("sign-in: %v", err)
	}
	if undo == nil {
		t.Fatal("sign-in returned no undo")
	}
	store, err := config.ProfileStoreFor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if active, err := store.Load(server.URL); err != nil || active.CLIClientSessionID != "cls_recipe" {
		t.Fatalf("the recipe sign-in is not active: %+v %v", active, err)
	}

	if err := undo(ctx); err != nil {
		t.Fatalf("undo: %v", err)
	}
	if _, err := store.Load(server.URL); !errors.Is(err, config.ErrNoCredentials) {
		t.Fatalf("the recipe sign-in was kept after the undo: %v", err)
	}
	mu.Lock()
	gotRevoked := revoked
	mu.Unlock()
	if gotRevoked != 1 {
		t.Fatalf("the recipe session was revoked %d times, want 1", gotRevoked)
	}
	if cfg.Auth.AllowFileFallback {
		t.Fatal("the undo did not restore allow_file_fallback in the config")
	}
	reloaded, err := config.Load(cfg.Path())
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Auth.AllowFileFallback {
		t.Fatal("the undo did not save the restored allow_file_fallback")
	}
}

func covDaemonCmdWriteData(t *testing.T, w http.ResponseWriter, data any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
		t.Error(err)
	}
}

// covDaemonCmdAcceptPeerEnrollment answers the CLI's fresh peer-identity bootstrap with the trust set its own root
// makes (the recipeenroll signin_test handler, for a plain-http server the production client can reach).
func covDaemonCmdAcceptPeerEnrollment(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	var input api.E2EEBootstrapInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		t.Error(err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	public, err := base64.RawURLEncoding.DecodeString(input.RootPublicKey)
	if err != nil {
		t.Error(err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	digest := sha256.Sum256(public)
	fingerprint := hex.EncodeToString(digest[:])
	covDaemonCmdWriteData(t, w, api.E2EEBootstrapResult{KeyID: "aek_" + fingerprint, TrustedKeys: []api.E2EEKey{{KeyID: "aek_" + fingerprint, PublicKey: input.RootPublicKey, Fingerprint: fingerprint, Generation: 1}}, Certificate: input.Certificate})
}
