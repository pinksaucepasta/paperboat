package httpapi

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
)

// The largest valid flow batch (MaxFlows flows, every string at its limit) must reach machine proof (401), and a
// larger body is refused before proof (400) without being buffered past the cap.
func TestNativeFlowsBodyCap(t *testing.T) {
	now := time.Now().UTC()
	ended := now
	id := strings.Repeat("i", 128)
	batch := nativeflow.Batch{Dropped: math.MaxInt64}
	for range nativeflow.MaxFlows {
		batch.Flows = append(batch.Flows, nativeflow.Flow{ID: strings.Repeat("a", 32), Outcome: "denied", Reason: "login_not_allowed", Consumer: "config_compare",
			Target: strings.Repeat("<", nativeflow.MaxTarget), AccessSessionID: id, PeerAccountID: id, PeerEndpointID: id, Mode: "unknown", NodeID: id,
			StartedAt: now, LastSeen: now, EndedAt: &ended, CloseReason: "host_restarted", UploadBytes: math.MaxInt64, DownloadBytes: math.MaxInt64, Count: math.MaxInt32})
	}
	body, err := json.Marshal(batch)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) > maxNativeFlowBody {
		t.Fatalf("largest batch is %d bytes, over the %d byte cap", len(body), maxNativeFlowBody)
	}
	w := httptest.NewRecorder()
	resourceUsageNativeFlows(nil, nil, nil)(w, httptest.NewRequest("POST", nativeflow.Path, bytes.NewReader(body)))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("largest batch status %d body %s; want 401 from machine proof", w.Code, w.Body.String())
	}
	over := &countingZeroBody{}
	r := httptest.NewRequest("POST", nativeflow.Path, nil)
	r.Body = over
	w = httptest.NewRecorder()
	resourceUsageNativeFlows(nil, nil, nil)(w, r)
	if w.Code != http.StatusBadRequest || over.read > maxNativeFlowBody+32<<10 {
		t.Fatalf("oversized body: status %d, read %d", w.Code, over.read)
	}
}

// Both machine upload routes allow their burst per machine credential, then answer 429 rate_limited with
// Retry-After before the body or proof is read; another machine keeps its own bucket.
func TestNativeUploadsAreRateLimitedPerMachine(t *testing.T) {
	const burst = 3
	routes := map[string]func(*ratelimit.Limiter) http.HandlerFunc{
		"/v1/usage/native": func(l *ratelimit.Limiter) http.HandlerFunc { return resourceUsageNative(nil, nil, l) },
		nativeflow.Path:    func(l *ratelimit.Limiter) http.HandlerFunc { return resourceUsageNativeFlows(nil, nil, l) },
	}
	for path, handler := range routes {
		serve := handler(ratelimit.New(60, burst, 1000))
		request := func(token string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			serve(w, r)
			return w
		}
		for i := range burst {
			if w := request("machine-a"); w.Code != http.StatusUnauthorized {
				t.Fatalf("%s request %d within the limit: status %d, want 401 from machine proof", path, i+1, w.Code)
			}
		}
		limited := request("machine-a")
		if limited.Code != http.StatusTooManyRequests || limited.Header().Get("Retry-After") == "" || !strings.Contains(limited.Body.String(), `"rate_limited"`) {
			t.Fatalf("%s request %d: status %d retry-after %q body %s, want 429 rate_limited", path, burst+1, limited.Code, limited.Header().Get("Retry-After"), limited.Body.String())
		}
		if w := request("machine-b"); w.Code != http.StatusUnauthorized {
			t.Fatalf("%s: another machine was limited: status %d", path, w.Code)
		}
	}
}
