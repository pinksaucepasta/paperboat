package recipeenroll

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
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
		return "", config.ErrNoCredentials
	}
	return value, nil
}

func (m *memorySecrets) Delete(ref string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.values, ref)
	return nil
}

// A failed pairing's sign-in is removed from the store, revoked at the server and the configuration saved; with
// nothing stored there is nothing to revoke.
func TestSignOutRemovesRevokesAndSavesTheConfiguration(t *testing.T) {
	var mu sync.Mutex
	revoked := ""
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/auth/token/revoke" {
			mu.Lock()
			revoked = r.Header.Get("Authorization")
			mu.Unlock()
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	dir := t.TempDir()
	cfg, err := config.Load(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ServerURL = server.URL
	store := config.ProfileStore{Path: filepath.Join(dir, "profiles.json"), Secrets: &memorySecrets{values: map[string]string{}}}
	credential := config.Credential{AccessToken: "at", RefreshToken: "rt", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour)}
	if err := store.Save(config.Profile{Issuer: server.URL, CLIClientSessionID: "cs_1"}, credential); err != nil {
		t.Fatal(err)
	}
	if err := SignOut(t.Context(), cfg, store, server.Client()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(server.URL); !errors.Is(err, config.ErrNoCredentials) {
		t.Fatalf("the sign-in is still stored: %v", err)
	}
	if _, err := os.Stat(cfg.Path()); err != nil {
		t.Fatalf("the configuration was not saved: %v", err)
	}
	mu.Lock()
	got := revoked
	revoked = ""
	mu.Unlock()
	if got != "Bearer rt" {
		t.Fatalf("revoked %q, want the session's refresh token", got)
	}
	if err := SignOut(t.Context(), cfg, store, server.Client()); err != nil || revoked != "" {
		t.Fatalf("signing out with nothing stored = %v, revoked %q", err, revoked)
	}
}
