package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
)

func renewalProofFor(helperID string) string {
	payload, _ := json.Marshal(map[string]any{"helper_id": helperID, "environment_id": "env_1"})
	envelope, _ := json.Marshal(map[string]string{"alg": "EdDSA", "payload": base64.RawURLEncoding.EncodeToString(payload), "signature": "x"})
	return base64.RawURLEncoding.EncodeToString(envelope)
}

func onNetwork(r *http.Request, network string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), requestNetworkContextKey{}, network))
}

// An old client that retries a refused renewal at once (rehearsal 2026-11-30: ~1 a second) against the new server: the
// handler (its database lookup) sees at most a few requests a minute, every answer is a final needs_login or a 429
// with Retry-After, one alert fires naming the machine, and a neighbour on the same network can still sign in.
func TestRenewalStormFromAnOldClientIsCheapBoundedAndAlertedOnce(t *testing.T) {
	wall := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return wall }
	var alerts []string
	renewals := newRenewalRefusals(now, func(_ context.Context, helperID string, _ int) { alerts = append(alerts, helperID) })
	var lookups, neighbourCalls atomic.Int32
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/helper-identity-renewals" {
			lookups.Add(1)
			writeHelperRenewalFailure(w, r, controlplane.ErrHelperProof)
			return
		}
		neighbourCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	})
	// The production sign-in budget shape: 10 a minute, burst 10.
	handler := signInLimitWith(ratelimit.NewWithClock(10, 10, 1000, now), renewals, next)
	codes := map[int]int{}
	for second := range 180 { // three minutes, one renewal a second
		wall = wall.Add(time.Second)
		request := onNetwork(httptest.NewRequest(http.MethodPost, "/v1/helper-identity-renewals", strings.NewReader(`{"operation_id":"op_storm_1"}`)), "203.0.113.0/24")
		request.Header.Set("X-Paperboat-Machine-Proof", renewalProofFor("hlp_stale"))
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		codes[recorder.Code]++
		switch recorder.Code {
		case http.StatusUnauthorized:
			if !strings.Contains(recorder.Body.String(), `"needs_login"`) {
				t.Fatalf("second %d: refusal is not final: %s", second, recorder.Body.String())
			}
		case http.StatusTooManyRequests:
			if recorder.Header().Get("Retry-After") == "" {
				t.Fatalf("second %d: 429 without Retry-After", second)
			}
		default:
			t.Fatalf("second %d: status %d", second, recorder.Code)
		}
	}
	// Burst 3, then one a minute: 3 + 3 over three minutes.
	if got := lookups.Load(); got > renewalFailuresBurst+3 {
		t.Fatalf("%d renewal lookups in 3 minutes, want at most %d (codes %v)", got, renewalFailuresBurst+3, codes)
	}
	if len(alerts) != 1 || alerts[0] != "hlp_stale" {
		t.Fatalf("alerts %v, want one naming hlp_stale", alerts)
	}
	// The neighbour's real sign-in exchange on the same network is not charged for the storm.
	neighbour := onNetwork(httptest.NewRequest(http.MethodPost, "/v1/helper-enrollments", strings.NewReader(`{}`)), "203.0.113.0/24")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, neighbour)
	if recorder.Code != http.StatusOK || neighbourCalls.Load() != 1 {
		t.Fatalf("neighbour enrollment answered %d, want it served", recorder.Code)
	}
}

// Log lines for one refused credential are sampled after the first few; the refusal is still counted.
func TestRenewalRefusalLogsAreSampled(t *testing.T) {
	renewals := newRenewalRefusals(nil, func(context.Context, string, int) {})
	before := renewalRefusalsTotal.Load()
	var logged int
	for range 50 {
		if renewals.logged("k") {
			logged++
		}
		renewals.refused(context.Background(), "k", "hlp_1")
	}
	if logged != renewalLoggedPerKey {
		t.Fatalf("%d of 50 refusals logged, want %d", logged, renewalLoggedPerKey)
	}
	if renewalRefusalsTotal.Load()-before != 50 {
		t.Fatal("sampled refusals were not counted")
	}
}

// A 429 that names no wait gets a Retry-After anyway.
func TestEvery429CarriesRetryAfter(t *testing.T) {
	recorder := httptest.NewRecorder()
	writeError(recorder, httptest.NewRequest(http.MethodPost, "/v1/x", nil), http.StatusTooManyRequests, "team_inbox_limit", "busy")
	if recorder.Header().Get("Retry-After") == "" {
		t.Fatal("429 without Retry-After")
	}
}
