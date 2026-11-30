package clientauthority

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// An entry stamped slightly after the caller's clock (a background refresh read the server-adjusted clock later,
// or the clock moved back) is served from the cache, not re-resolved; the Windows RC run failed a warm-up with
// "peer authority resolution failed" this way.
func TestResolveLocalServesAnEntryStampedAfterTheCallersClock(t *testing.T) {
	calls := 0
	cache := NewCache()
	cache.resolveLocal = func(_ context.Context, request Request) (Authority, error) {
		calls++
		if calls > 1 {
			return Authority{}, errors.New("server refused")
		}
		var authority Authority
		authority.LocalCertificate.Claims.ExpiresAt = request.Now.Add(24 * time.Hour)
		return authority, nil
	}
	start := time.Now().UTC()
	if _, err := cache.ResolveLocal(context.Background(), Request{AccountID: "a", CLIClientSessionID: "s", Now: start}); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.ResolveLocal(context.Background(), Request{AccountID: "a", CLIClientSessionID: "s", Now: start.Add(-15 * time.Millisecond)}); err != nil || calls != 1 {
		t.Fatalf("err=%v resolutions=%d, want the cached entry", err, calls)
	}
}

// A 503 burst (Paperboat overloaded) does not fail a caller holding a verified identity whose certificate is still
// valid; a refusal (403) still does.
func TestResolveLocalKeepsTheVerifiedIdentityThroughA503(t *testing.T) {
	var answer error
	cache := NewCache()
	cache.resolveLocal = func(_ context.Context, request Request) (Authority, error) {
		if answer != nil {
			return Authority{}, classifyResolutionFailure(context.Background(), answer)
		}
		var authority Authority
		authority.LocalCertificate.Claims.ExpiresAt = request.Now.Add(time.Hour)
		return authority, nil
	}
	start := time.Now().UTC()
	at := func(d time.Duration) error {
		_, err := cache.ResolveLocal(context.Background(), Request{AccountID: "a", CLIClientSessionID: "s", Now: start.Add(d)})
		return err
	}
	if err := at(0); err != nil {
		t.Fatal(err)
	}
	answer = &api.APIError{Status: 503}
	nearExpiry := time.Hour - time.Minute // inside localCertificateMargin: the caller waits for the server
	if err := at(nearExpiry); err != nil {
		t.Fatalf("503 failed a valid identity: %v", err)
	}
	answer = &api.APIError{Status: 403}
	if err := at(nearExpiry); err == nil {
		t.Fatal("a refusal was hidden")
	}
}
