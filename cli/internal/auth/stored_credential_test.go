package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

func storedCredentialFixture(t *testing.T, issuer string, expires time.Time) config.ProfileStore {
	t.Helper()
	dir := t.TempDir()
	store := config.ProfileStore{Path: dir, Secrets: config.FileSecretStore{Dir: filepath.Join(dir, "secrets")}}
	if err := store.Save(config.Profile{Issuer: issuer, CLIClientSessionID: "cls_1", AccessExpiresAt: expires}, config.Credential{AccessToken: "access-saved", RefreshToken: "refresh-saved", ExpiresAt: expires}); err != nil {
		t.Fatal(err)
	}
	return store
}

// P-23: a token inside its 60 s refresh window is still good for a stream open, and a refresh in flight (holding
// retry.mu while Paperboat does not answer) must not hold the reader.
func TestStoredCredentialServesAValidTokenWithoutRefreshOrWaiting(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("StoredCredential reached the server: %s", r.URL.Path)
	}))
	defer server.Close()
	store := storedCredentialFixture(t, server.URL, time.Now().Add(30*time.Second)) // inside refreshBefore
	source := (&Source{Store: store, Issuer: server.URL}).WithContext(context.Background())
	source.retry.mu.Lock() // a refresh in flight
	done := make(chan struct{})
	go func() {
		defer close(done)
		credential, err := source.StoredCredential()
		if err != nil || credential.AccessToken != "access-saved" || credential.RefreshToken != "refresh-saved" {
			t.Errorf("credential=%q err=%v", credential.AccessToken, err)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("StoredCredential waited for the refresh in flight")
	}
	source.retry.mu.Unlock()
}

func TestStoredCredentialRefusesAnExpiringTokenALatchedSignOutAndAnEndedLifetime(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"error":{"code":"invalid_grant","message":"private text"}}`))
	}))
	defer server.Close()

	expiring := (&Source{Store: storedCredentialFixture(t, server.URL, time.Now().Add(storedCredentialMargin/2)), Issuer: server.URL}).WithContext(context.Background())
	if credential, err := expiring.StoredCredential(); err == nil || credential.AccessToken != "" {
		t.Fatalf("a token ending within the margin was handed out: %q", credential.AccessToken)
	}

	signedOut := (&Source{Store: storedCredentialFixture(t, server.URL, time.Now().Add(time.Hour)), Issuer: server.URL}).WithContext(context.Background())
	if _, err := signedOut.Refresh(); err == nil {
		t.Fatal("rejected refresh succeeded")
	}
	var refused *SignedOutError
	if credential, err := signedOut.StoredCredential(); !errors.As(err, &refused) || credential.AccessToken != "" {
		t.Fatalf("a signed-out session's token was handed out: %q err=%v", credential.AccessToken, err)
	}
	signedOut.retry.mu.Lock() // a refresh in flight must not hide the latch
	credential, err := signedOut.StoredCredential()
	signedOut.retry.mu.Unlock()
	if !errors.As(err, &refused) || credential.AccessToken != "" {
		t.Fatalf("signed-out latch skipped while a refresh held the lock: %q err=%v", credential.AccessToken, err)
	}

	// Signing in again (a new saved credential) lifts the latch at once, before any Credential call resets it.
	expires := time.Now().Add(time.Hour)
	if err := signedOut.Store.Replace(config.Profile{Issuer: server.URL, CLIClientSessionID: "cls_2", AccessExpiresAt: expires}, config.Credential{AccessToken: "access-new", RefreshToken: "refresh-new", ExpiresAt: expires}); err != nil {
		t.Fatal(err)
	}
	if credential, err := signedOut.StoredCredential(); err != nil || credential.AccessToken != "access-new" {
		t.Fatalf("after signing in again: %q err=%v", credential.AccessToken, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ended := (&Source{Store: storedCredentialFixture(t, server.URL, time.Now().Add(time.Hour)), Issuer: server.URL}).WithContext(ctx)
	if _, err := ended.StoredCredential(); !errors.Is(err, context.Canceled) {
		t.Fatalf("ended lifetime: err=%v", err)
	}
}
