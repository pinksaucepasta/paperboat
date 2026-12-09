package tunnel

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"

	"github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

type failingAuth struct{ err error }

func (a failingAuth) Credential() (config.Credential, error) { return config.Credential{}, a.err }

// An offline dial survives an access token whose refresh cannot reach Paperboat (F5-08 M: a client whose 10-minute
// token expired during the outage could not start `pb ssh`); an online dial and any other failure still stop.
func TestDialCredentialOfflineSurvivesUnreachableRefresh(t *testing.T) {
	unreachable := &auth.CredentialFailure{Cause: fmt.Errorf("refresh Paperboat session: %w", &clientapi.CallFailure{Message: "paperboat-server request failed", Err: &url.Error{Op: "Post", URL: "https://example.test/refresh", Err: errors.New("connect: invalid argument")}})}
	for _, test := range []struct {
		name    string
		err     error
		offline bool
		fails   bool
	}{
		{"offline, refresh unreachable", unreachable, true, false},
		{"online, refresh unreachable", unreachable, false, true},
		{"offline, signed out", &auth.SignedOutError{Cause: &auth.CredentialFailure{Cause: config.ErrNoCredentials}}, true, true},
	} {
		_, err := dialCredential(context.Background(), failingAuth{test.err}, test.offline)
		if (err != nil) != test.fails {
			t.Errorf("%s: err = %v, want failure %v", test.name, err, test.fails)
		}
	}
}

// blockingAuth is an account source whose refresh never answers while the API is cut (Credential blocks until release).
type blockingAuth struct {
	release chan struct{}
	asked   atomic.Int32
	stored  *config.Credential // StoredCredential's answer; nil: the saved token has expired
}

func (a *blockingAuth) Credential() (config.Credential, error) {
	a.asked.Add(1)
	<-a.release
	return config.Credential{}, errors.New("released")
}

type blockingStoredAuth struct{ *blockingAuth }

func (a blockingStoredAuth) StoredCredential() (config.Credential, error) {
	if a.stored == nil {
		return config.Credential{}, &auth.CredentialFailure{Cause: config.ErrNoCredentials}
	}
	return *a.stored, nil
}

// P-23 (G-46 r24 macOS #1, support_b718d84a): late in an API outage the client's token entered its refresh window, the
// next offline pb exec waited 28.6 s in that refresh and its 10 s stream open failed with "service is not ready yet".
func TestOfflineDialNeverWaitsOutABlockedRefresh(t *testing.T) {
	previous := offlineCredentialWait
	offlineCredentialWait = 100 * time.Millisecond
	defer func() { offlineCredentialWait = previous }()
	valid := config.Credential{AccessToken: "access-saved", RefreshToken: "refresh-saved", ExpiresAt: time.Now().Add(30 * time.Second)}

	within := func(t *testing.T, name string, budget time.Duration, call func() (config.Credential, error)) (config.Credential, error) {
		t.Helper()
		type answer struct {
			credential config.Credential
			err        error
		}
		done := make(chan answer, 1)
		go func() { c, err := call(); done <- answer{c, err} }()
		select {
		case got := <-done:
			return got.credential, got.err
		case <-time.After(budget):
			t.Fatalf("%s: the dial waited on the blocked refresh", name)
			return config.Credential{}, nil
		}
	}

	// A token still valid (inside its refresh window) is used as saved: no refresh at all.
	a := &blockingAuth{release: make(chan struct{}), stored: &valid}
	credential, err := within(t, "valid saved token", 2*time.Second, func() (config.Credential, error) {
		return dialCredential(context.Background(), blockingStoredAuth{a}, true)
	})
	if err != nil || credential.AccessToken != "access-saved" || a.asked.Load() != 0 {
		t.Fatalf("valid saved token: credential=%q err=%v refreshes=%d", credential.AccessToken, err, a.asked.Load())
	}

	// An expired token gets a short refresh; a refresh that cannot answer leaves the dial offline, as unreachable does.
	b := &blockingAuth{release: make(chan struct{})}
	credential, err = within(t, "expired saved token", 2*time.Second, func() (config.Credential, error) {
		return dialCredential(context.Background(), blockingStoredAuth{b}, true)
	})
	if err != nil || credential.AccessToken != "" || b.asked.Load() != 1 {
		t.Fatalf("expired saved token: credential=%q err=%v refreshes=%d", credential.AccessToken, err, b.asked.Load())
	}
	close(b.release)

	// A source without a saved-token read is bounded the same way.
	c := &blockingAuth{release: make(chan struct{})}
	if _, err := within(t, "plain source", 2*time.Second, func() (config.Credential, error) {
		return dialCredential(context.Background(), c, true)
	}); err != nil {
		t.Fatalf("plain source: err=%v", err)
	}
	close(c.release)

	// The dial's own end still ends the wait.
	d := &blockingAuth{release: make(chan struct{})}
	offlineCredentialWait = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := within(t, "ended dial", 2*time.Second, func() (config.Credential, error) {
		return dialCredential(ctx, blockingStoredAuth{d}, true)
	}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ended dial: err=%v", err)
	}
	close(d.release)

	// An online dial needs a fresh credential from Credential, never the saved read.
	e := &blockingAuth{release: make(chan struct{}), stored: &valid}
	close(e.release)
	if _, err := dialCredential(context.Background(), blockingStoredAuth{e}, false); err == nil || e.asked.Load() != 1 {
		t.Fatalf("online dial: err=%v refreshes=%d", err, e.asked.Load())
	}
}
