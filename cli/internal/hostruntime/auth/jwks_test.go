package auth

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/base64url/base64urltest"
)

type fetcherFunc func(context.Context) (io.ReadCloser, error)

func (f fetcherFunc) Fetch(ctx context.Context) (io.ReadCloser, time.Duration, error) {
	body, err := f(ctx)
	return body, 0, err
}

func jwksFor(keyID string, key ed25519.PublicKey) string {
	return `{"keys":[{"kty":"OKP","crv":"Ed25519","use":"sig","alg":"EdDSA","kid":"` + keyID + `","x":"` + base64.RawURLEncoding.EncodeToString(key) + `"}]}`
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func TestHTTPJWKSFetcherRequiresAllowedHTTPSAndSuccessfulResponse(t *testing.T) {
	for _, endpoint := range []string{"http://keys.test/jwks", "https://other.test/jwks", "https://user@keys.test/jwks"} {
		if _, err := NewHTTPJWKSFetcher(endpoint, []string{"keys.test"}, roundTripperFunc(nil)); !errors.Is(err, ErrJWKSInvalid) {
			t.Fatalf("endpoint=%s err=%v", endpoint, err)
		}
	}
	var accept string
	fetcher, err := NewHTTPJWKSFetcher("https://keys.test/.well-known/jwks.json", []string{"keys.test"}, roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		accept = request.Header.Get("Accept")
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"keys":[]}`)), Request: request}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	body, _, err := fetcher.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	body.Close()
	if accept != "application/json" {
		t.Fatalf("accept=%q", accept)
	}

	fetcher.client.Transport = roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("unavailable")), Request: request}, nil
	})
	if body, _, err := fetcher.Fetch(context.Background()); !errors.Is(err, ErrJWKSInvalid) || body != nil {
		t.Fatalf("body=%v err=%v", body, err)
	}
}

func TestJWKSRefreshRotationExpiryAndFailureRetention(t *testing.T) {
	clock := &fixedClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	first := ed25519.PublicKey(make([]byte, ed25519.PublicKeySize))
	first[0] = 1
	second := ed25519.PublicKey(make([]byte, ed25519.PublicKeySize))
	second[0] = 2
	body := jwksFor("key-1", first)
	cache, err := NewJWKSCache(JWKSConfig{Clock: clock, TTL: time.Minute, Fetcher: fetcherFunc(func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(body)), nil })})
	if err != nil {
		t.Fatal(err)
	}
	if err := cache.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if key, ok, err := cache.Lookup(context.Background(), "key-1"); err != nil || !ok || key[0] != 1 {
		t.Fatalf("key=%v ok=%v err=%v", key, ok, err)
	}
	clock.now = clock.now.Add(time.Minute)
	body = jwksFor("key-2", second)
	if err := cache.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if key, ok, _ := cache.Lookup(context.Background(), "key-1"); !ok || key[0] != 1 {
		t.Fatal("retired key was not retained through credential lifetime")
	}
	if key, ok, _ := cache.Lookup(context.Background(), "key-2"); !ok || key[0] != 2 {
		t.Fatalf("rotated key=%v ok=%v", key, ok)
	}
	body = `{"keys":[{"kid":"bad"}]}`
	clock.now = clock.now.Add(jwksRefreshCooldown)
	if err := cache.Refresh(context.Background()); !errors.Is(err, ErrJWKSInvalid) {
		t.Fatalf("err=%v", err)
	}
	if _, ok, _ := cache.Lookup(context.Background(), "key-2"); !ok {
		t.Fatal("malformed refresh discarded last good keys")
	}
	clock.now = clock.now.Add(time.Minute)
	if _, ok, _ := cache.Lookup(context.Background(), "key-2"); ok {
		t.Fatal("expired key remained available")
	}
	clock.now = clock.now.Add(DefaultRetainMissing)
	if _, ok, _ := cache.Lookup(context.Background(), "key-1"); ok {
		t.Fatal("retired key remained beyond retention")
	}
}

// A JWKS key has exactly one accepted spelling: x with a flipped unused trailing bit or a CR/LF is refused.
func TestJWKSRefusesNonCanonicalKeySpellings(t *testing.T) {
	key := ed25519.PublicKey(make([]byte, ed25519.PublicKeySize))
	key[0] = 1
	canonical := base64.RawURLEncoding.EncodeToString(key)
	variants := base64urltest.NonCanonical(canonical)
	if len(variants) != 2 {
		t.Fatalf("key has no unused trailing bits: %d variants", len(variants))
	}
	for _, x := range append([]string{canonical}, variants...) {
		body := strings.Replace(jwksFor("key-1", key), canonical, strings.ReplaceAll(x, "\n", `\n`), 1)
		cache, err := NewJWKSCache(JWKSConfig{Clock: &fixedClock{now: time.Now()}, Fetcher: fetcherFunc(func(context.Context) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader(body)), nil
		})})
		if err != nil {
			t.Fatal(err)
		}
		err = cache.Refresh(context.Background())
		if x == canonical && err != nil {
			t.Fatalf("canonical key refused: %v", err)
		}
		if x != canonical && !errors.Is(err, ErrJWKSInvalid) {
			t.Fatalf("x spelled %q: err=%v", x, err)
		}
	}
}

func TestJWKSBoundsBodyKeysAndDuplicateFields(t *testing.T) {
	clock := &fixedClock{now: time.Now()}
	for name, testCase := range map[string]struct {
		body     string
		expected error
	}{
		"body":      {strings.Repeat("x", 65), ErrJWKSOverLimit},
		"duplicate": {`{"keys":[],"keys":[]}`, ErrJWKSInvalid},
		"empty":     {`{"keys":[]}`, ErrJWKSOverLimit},
	} {
		t.Run(name, func(t *testing.T) {
			cache, err := NewJWKSCache(JWKSConfig{Clock: clock, MaxBytes: 64, Fetcher: fetcherFunc(func(context.Context) (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader(testCase.body)), nil
			})})
			if err != nil {
				t.Fatal(err)
			}
			if err := cache.Refresh(context.Background()); !errors.Is(err, testCase.expected) {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

func TestJWKSConcurrentRefreshesAreSerialized(t *testing.T) {
	clock := &fixedClock{now: time.Now()}
	key := ed25519.PublicKey(make([]byte, ed25519.PublicKeySize))
	var active, maximum atomic.Int32
	release := make(chan struct{})
	var once sync.Once
	cache, err := NewJWKSCache(JWKSConfig{Clock: clock, Fetcher: fetcherFunc(func(context.Context) (io.ReadCloser, error) {
		current := active.Add(1)
		for {
			previous := maximum.Load()
			if current <= previous || maximum.CompareAndSwap(previous, current) {
				break
			}
		}
		once.Do(func() { close(release) })
		<-release
		active.Add(-1)
		return io.NopCloser(strings.NewReader(jwksFor("key", key))), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	var wait sync.WaitGroup
	for range 20 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			if err := cache.Refresh(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	wait.Wait()
	if maximum.Load() != 1 {
		t.Fatalf("concurrent fetches=%d", maximum.Load())
	}
}

func TestJWKSPersistenceLoadsOnlyFreshValidatedMaterial(t *testing.T) {
	clock := &fixedClock{now: time.Now().UTC()}
	key := ed25519.PublicKey(make([]byte, ed25519.PublicKeySize))
	path := filepath.Join(t.TempDir(), "authorization", "jwks.json")
	cache, err := NewJWKSCache(JWKSConfig{Clock: clock, TTL: time.Minute, PersistencePath: path, Fetcher: fetcherFunc(func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(jwksFor("persisted", key))), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	if err := cache.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil || !secureJWKSFile(path, info) {
		t.Fatalf("persisted info=%v err=%v", info, err)
	}
	offline, err := NewJWKSCache(JWKSConfig{Clock: clock, TTL: time.Minute, PersistencePath: path, Fetcher: fetcherFunc(func(context.Context) (io.ReadCloser, error) {
		return nil, errors.New("offline")
	})})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := offline.Lookup(context.Background(), "persisted"); err != nil || !ok {
		t.Fatalf("fresh persisted key ok=%v err=%v", ok, err)
	}
	clock.now = clock.now.Add(time.Minute)
	stale, err := NewJWKSCache(JWKSConfig{Clock: clock, TTL: time.Minute, PersistencePath: path, Fetcher: fetcherFunc(func(context.Context) (io.ReadCloser, error) { return nil, errors.New("offline") })})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := stale.Lookup(context.Background(), "persisted"); ok {
		t.Fatal("stale persisted authorization material was accepted")
	}
}

func TestJWKSRefreshCooldownCollapsesUnknownKeyMisses(t *testing.T) {
	clock := &fixedClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	key := ed25519.PublicKey(make([]byte, ed25519.PublicKeySize))
	body := jwksFor("key-1", key)
	var fetches atomic.Int32
	cache, err := NewJWKSCache(JWKSConfig{Clock: clock, TTL: time.Minute, Fetcher: fetcherFunc(func(context.Context) (io.ReadCloser, error) {
		fetches.Add(1)
		return io.NopCloser(strings.NewReader(body)), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() { defer wg.Done(); _ = cache.Refresh(context.Background()) }()
	}
	wg.Wait()
	if got := fetches.Load(); got != 1 {
		t.Fatalf("fetches=%d for 50 concurrent misses, want 1", got)
	}
	body = jwksFor("key-2", key)
	_ = cache.Refresh(context.Background())
	if _, ok, _ := cache.Lookup(context.Background(), "key-2"); ok || fetches.Load() != 1 {
		t.Fatal("refresh inside the cooldown fetched again")
	}
	clock.now = clock.now.Add(jwksRefreshCooldown)
	if err := cache.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := cache.Lookup(context.Background(), "key-2"); !ok || fetches.Load() != 2 {
		t.Fatal("newly published key not found after the cooldown")
	}
}

// a test VM run8: a restarted carrier began with an empty key cache, because the persisted document was dropped after the
// 5 minute default although the server had said it stays current for an hour (a running process trusts it that long),
// so the first stream's credential check waited for a network fetch (stream_authorize 2.2 s).
func TestJWKSPersistedDocumentKeepsTheServersLifetimeAcrossRestart(t *testing.T) {
	clock := &fixedClock{now: time.Now().UTC()}
	key := ed25519.PublicKey(make([]byte, ed25519.PublicKeySize))
	path := filepath.Join(t.TempDir(), "authorization", "jwks.json")
	config := func(fetcher JWKSFetcher) JWKSConfig {
		return JWKSConfig{Clock: clock, TTL: 5 * time.Minute, PersistencePath: path, Fetcher: fetcher}
	}
	first, err := NewJWKSCache(config(maxAgeFetcher{body: func() string { return jwksFor("persisted", key) }, maxAge: time.Hour}))
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	offline := fetcherFunc(func(context.Context) (io.ReadCloser, error) { return nil, errors.New("offline") })
	clock.now = clock.now.Add(10 * time.Minute)
	restarted, err := NewJWKSCache(config(offline))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := restarted.Lookup(context.Background(), "persisted"); !ok {
		t.Fatal("restarted process dropped a persisted key the server still calls current")
	}
	clock.now = clock.now.Add(51 * time.Minute)
	expired, err := NewJWKSCache(config(offline))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := expired.Lookup(context.Background(), "persisted"); ok {
		t.Fatal("persisted key outlived the document's lifetime")
	}
}
