package clientauthority

import (
	"context"
	"errors"
	"testing"
	"time"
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
