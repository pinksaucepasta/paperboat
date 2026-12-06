//go:build darwin || linux

package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A damaged pending sign-in, a wrongly-moded secret directory or another file in its place never stops a
// new sign-in (user decision 12-07): the pending state is dropped and the directory made usable again.
func TestLoginStartsFromDamagedLocalState(t *testing.T) {
	dir := t.TempDir()
	store := ProfileStore{Path: dir, Secrets: FileSecretStore{Dir: filepath.Join(dir, "secrets")}}
	const issuer = "https://paperboat.example.test"
	normalized, err := NormalizeIssuer(issuer)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(store.Secrets.(FileSecretStore).Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	pending := store.Secrets.(FileSecretStore).path(store.browserLoginRef(normalized))
	if err := os.WriteFile(pending, []byte("{damaged"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := store.WithBrowserLogin(issuer, func(state *BrowserLoginState, _ func() error) error {
		if *state != (BrowserLoginState{}) {
			t.Fatalf("damaged pending state was used: %+v", state)
		}
		return nil
	}); err != nil {
		t.Fatalf("a damaged pending sign-in stopped login: %v", err)
	}
	secrets := store.Secrets.(FileSecretStore).Dir
	if err := os.Chmod(secrets, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(store.profilePath(normalized)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.profilePath(normalized), []byte("{damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.AbandonLocalSignIn(issuer); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(secrets); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("secret directory not repaired: %v %v", info, err)
	}
	if _, err := store.Load(issuer); !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("damaged profile kept: %v", err)
	}
	if err := store.Secrets.Set("probe", "1"); err != nil {
		t.Fatalf("file store unusable after repair: %v", err)
	}
	// Something else where the secret directory belongs is moved aside, not refused.
	if err := os.RemoveAll(secrets); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secrets, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.AbandonLocalSignIn(issuer); err != nil {
		t.Fatal(err)
	}
	if err := store.Secrets.Set("probe", "1"); err != nil {
		t.Fatalf("file store unusable after a file sat in its place: %v", err)
	}
}
