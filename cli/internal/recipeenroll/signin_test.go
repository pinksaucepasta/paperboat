package recipeenroll

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
)

type memorySecrets struct {
	mu     sync.Mutex
	values map[string]string
}

func (m *memorySecrets) Set(ref, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.values[ref] = value
	return nil
}

func (m *memorySecrets) Get(ref string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	value, ok := m.values[ref]
	if !ok {
		return "", config.ErrSecretNotFound
	}
	return value, nil
}

func (m *memorySecrets) Delete(ref string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.values, ref)
	return nil
}

// After the server refused the pairing, Undo puts back the sign-in the recipe one replaced (or removes the recipe one)
// and revokes the recipe session; when the server cannot revoke it now, it stays queued. The restored session is never
// queued for revocation. Run twice: a rerun gets the same state, not a kept recipe sign-in (main's
// TestRecipePairUndoesItsSignInWhenSetupIsRefused, at the store).
func TestUndoPutsThePreviousSignInBackAndRevokesTheRecipeSession(t *testing.T) {
	for _, test := range []struct {
		name                  string
		signedIn, revokeFails bool
	}{
		{"signed out", false, false},
		{"signed in", true, false},
		{"signed out, server unreachable for revoke", false, true},
		{"signed in, server unreachable for revoke", true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var revoked atomic.Int32
			server := recipeServer(t, test.revokeFails, &revoked)
			defer server.Close()
			dir := t.TempDir()
			cfg, err := config.Load(filepath.Join(dir, "config.json"))
			if err != nil {
				t.Fatal(err)
			}
			cfg.ServerURL = server.URL
			store := config.ProfileStore{Path: filepath.Join(dir, "profiles"), Secrets: &memorySecrets{values: map[string]string{}}}
			expires := time.Now().Add(time.Hour)
			previous := config.Credential{AccessToken: "old-access", RefreshToken: "old-refresh", TokenType: "Bearer", ExpiresAt: expires}
			if test.signedIn {
				if err := store.Save(config.Profile{Issuer: server.URL, CLIClientSessionID: "cls_old", Account: config.Account{ID: "usr_recipe"}, AccessExpiresAt: expires}, previous); err != nil {
					t.Fatal(err)
				}
			}
			session := clientapi.TokenSet{AccessToken: "rcp-access", RefreshToken: "rcp-refresh", TokenType: "Bearer", ExpiresIn: 3600, CLIClientSessionID: "cls_recipe"}
			for run := 1; run <= 2; run++ {
				signIn, err := CompleteSignIn(t.Context(), cfg, store, session, server.Client())
				if err != nil {
					t.Fatalf("run %d: sign-in: %v", run, err)
				}
				if active, err := store.Load(server.URL); err != nil || active.CLIClientSessionID != "cls_recipe" {
					t.Fatalf("run %d: recipe sign-in not active: %+v %v", run, active, err)
				}
				if err := signIn.Undo(t.Context(), server.Client()); err != nil {
					t.Fatalf("run %d: undo: %v", run, err)
				}
				pending, err := store.PendingRevocations(server.URL)
				if err != nil {
					t.Fatal(err)
				}
				queued := map[string]bool{}
				for _, p := range pending {
					queued[p.CLIClientSessionID] = true
				}
				got := int(revoked.Load())
				if test.revokeFails && (got != 0 || !queued["cls_recipe"]) || !test.revokeFails && (got != run || queued["cls_recipe"]) {
					t.Fatalf("run %d: recipe session revoked %d times, queued %v", run, got, queued["cls_recipe"])
				}
				if queued["cls_old"] {
					t.Fatalf("run %d: the restored session is queued for revocation", run)
				}
				profile, loadErr := store.Load(server.URL)
				if !test.signedIn {
					if !errors.Is(loadErr, config.ErrNoCredentials) {
						t.Fatalf("run %d: recipe sign-in kept: %+v %v", run, profile, loadErr)
					}
					continue
				}
				credential, credErr := store.CredentialFor(server.URL)
				if loadErr != nil || profile.CLIClientSessionID != "cls_old" || credErr != nil || credential.AccessToken != previous.AccessToken || credential.RefreshToken != previous.RefreshToken {
					t.Fatalf("run %d: previous sign-in not restored: %+v %v %v", run, profile, loadErr, credErr)
				}
			}
		})
	}
}

// When only saving the configuration fails, the recipe sign-in is already active: CompleteSignIn hands it back with
// the error, so Undo puts the previous sign-in back and revokes the recipe session instead of keeping it.
func TestCompleteSignInHandsBackItsSignInWhenTheConfigSaveFails(t *testing.T) {
	var revoked atomic.Int32
	server := recipeServer(t, false, &revoked)
	defer server.Close()
	dir := t.TempDir()
	cfg, err := config.Load(filepath.Join(dir, "blocked", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ServerURL = server.URL
	// A file where the config's directory belongs makes cfg.Save fail.
	if err := os.WriteFile(filepath.Join(dir, "blocked"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	store := config.ProfileStore{Path: filepath.Join(dir, "profiles"), Secrets: &memorySecrets{values: map[string]string{}}}
	previous := config.Credential{AccessToken: "old-access", RefreshToken: "old-refresh", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour)}
	if err := store.Save(config.Profile{Issuer: server.URL, CLIClientSessionID: "cls_old", Account: config.Account{ID: "usr_recipe"}, AccessExpiresAt: previous.ExpiresAt}, previous); err != nil {
		t.Fatal(err)
	}
	session := clientapi.TokenSet{AccessToken: "rcp-access", RefreshToken: "rcp-refresh", TokenType: "Bearer", ExpiresIn: 3600, CLIClientSessionID: "cls_recipe"}
	signIn, err := CompleteSignIn(t.Context(), cfg, store, session, server.Client())
	if err == nil || signIn == nil || !strings.Contains(err.Error(), "save the configuration") {
		t.Fatalf("sign-in = %v, err = %v; want the sign-in back with the save error", signIn, err)
	}
	if err := signIn.Undo(t.Context(), server.Client()); err != nil {
		t.Fatalf("undo: %v", err)
	}
	if revoked.Load() != 1 {
		t.Fatalf("recipe session revoked %d times, want 1", revoked.Load())
	}
	profile, err := store.Load(server.URL)
	if err != nil || profile.CLIClientSessionID != "cls_old" {
		t.Fatalf("previous sign-in not restored: %+v %v", profile, err)
	}
}

// recipeServer answers the recipe sign-in's requests and counts revocations of the recipe session.
func recipeServer(t *testing.T, revokeFails bool, revoked *atomic.Int32) *httptest.Server {
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/token/revoke":
			if revokeFails {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if r.Header.Get("Authorization") == "Bearer rcp-refresh" {
				revoked.Add(1)
			}
			w.WriteHeader(http.StatusNoContent)
		case "/v1/me":
			writeData(t, w, map[string]string{"id": "usr_recipe", "email": "ana@example.test", "status": "active"})
		case "/v1/e2ee/bootstrap":
			acceptPeerEnrollment(t, w, r)
		case "/v1/machines":
			writeData(t, w, map[string]any{"items": []any{}, "pagination": map[string]any{"limit": 200, "offset": 0, "total": 0, "next_offset": nil}})
		case "/v1/teams":
			writeData(t, w, []any{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

// Undo leaves a sign-in that changed since the pairing alone.
func TestUndoLeavesAChangedSignInAlone(t *testing.T) {
	dir := t.TempDir()
	store := config.ProfileStore{Path: filepath.Join(dir, "profiles"), Secrets: &memorySecrets{values: map[string]string{}}}
	issuer := "https://api.example.test"
	credential := config.Credential{AccessToken: "at", RefreshToken: "rt", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour)}
	if err := store.Save(config.Profile{Issuer: issuer, CLIClientSessionID: "cls_other", Account: config.Account{ID: "usr_1"}}, credential); err != nil {
		t.Fatal(err)
	}
	signIn := &SignIn{store: store, issuer: issuer, session: "cls_recipe", credential: credential}
	if err := signIn.Undo(t.Context(), nil); err == nil {
		t.Fatal("undo replaced a sign-in made since")
	}
	if active, err := store.Load(issuer); err != nil || active.CLIClientSessionID != "cls_other" {
		t.Fatalf("the newer sign-in changed: %+v %v", active, err)
	}
}

// The host child reads the refusal setup wrote last, on one line and bounded; anything else gets a general sentence.
func TestSetupOutputReadsTheRefusalLine(t *testing.T) {
	var output SetupOutput
	_, _ = output.Write([]byte(strings.Repeat("progress line\n", 1000)))
	refusal := "This machine is already registered in Paperboat; a recipe install only adds new machines.\nRun `pb uninstall`."
	if err := json.NewEncoder(&output).Encode(SetupRefusal{Message: refusal}); err != nil {
		t.Fatal(err)
	}
	if got := output.Refusal(); got != strings.Join(strings.Fields(refusal), " ") {
		t.Fatalf("refusal = %q", got)
	}
	_, _ = output.Write([]byte(`{"setup_refused":"` + strings.Repeat("é", 400) + `"}` + "\n"))
	if got := output.Refusal(); len(got) > 400 || !utf8.ValidString(got) {
		t.Fatalf("a long refusal was not cut at a rune: %d bytes", len(got))
	}
	for _, tail := range []string{"", "not json\n", "{}\n"} {
		other := SetupOutput{}
		_, _ = other.Write([]byte(tail))
		if got := other.Refusal(); !strings.Contains(got, "refused to add this machine") {
			t.Fatalf("tail %q: refusal = %q", tail, got)
		}
	}
}

func writeData(t *testing.T, w http.ResponseWriter, data any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
		t.Error(err)
	}
}

// acceptPeerEnrollment answers the CLI's fresh peer-identity bootstrap with the trust set its own root makes.
func acceptPeerEnrollment(t *testing.T, w http.ResponseWriter, r *http.Request) {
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
	writeData(t, w, api.E2EEBootstrapResult{KeyID: "aek_" + fingerprint, TrustedKeys: []api.E2EEKey{{KeyID: "aek_" + fingerprint, PublicKey: input.RootPublicKey, Fingerprint: fingerprint, Generation: 1}}, Certificate: input.Certificate})
}
