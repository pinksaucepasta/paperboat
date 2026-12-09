package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/flowlog"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/server/internal/resourceusage"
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

// Both machine upload routes allow their burst per verified machine, then answer 429 rate_limited with Retry-After
// before anything is decoded or stored; another machine keeps its own bucket. The verified machine is the key, so a
// machine cannot spread its uploads over several credentials, and an unverified request never takes a token.
func TestNativeUploadsAreRateLimitedPerMachine(t *testing.T) {
	const burst = 3
	verifier := machineProofVerifierFunc(func(_ context.Context, token string, _ []byte, _, _ string, _ []byte) (controlplane.MachineRequestClaims, error) {
		if token == "forged" {
			return controlplane.MachineRequestClaims{}, controlplane.ErrHelperProof
		}
		machine, _, _ := strings.Cut(token, "/")                          // "machine-a/1" and "machine-a/2" are two credentials of one machine
		return controlplane.MachineRequestClaims{MachineID: machine}, nil // generation 0: the service refuses it, 400
	})
	routes := map[string]func(*ratelimit.Limiter) http.HandlerFunc{
		"/v1/usage/native": func(l *ratelimit.Limiter) http.HandlerFunc {
			return resourceUsageNative(verifier, &resourceusage.Service{}, l)
		},
		nativeflow.Path: func(l *ratelimit.Limiter) http.HandlerFunc {
			return resourceUsageNativeFlows(verifier, flowlog.New(nil, config.Business{}), l)
		},
	}
	for path, handler := range routes {
		serve := handler(ratelimit.New(60, burst, 1000))
		request := func(token string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
			r.Header.Set("Authorization", "Bearer "+token)
			r.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString([]byte("proof")))
			w := httptest.NewRecorder()
			serve(w, r)
			return w
		}
		for range burst + 2 {
			if w := request("forged"); w.Code != http.StatusUnauthorized {
				t.Fatalf("%s forged credential: status %d, want 401", path, w.Code)
			}
		}
		for i := range burst {
			if w := request(fmt.Sprintf("machine-a/%d", i)); w.Code != http.StatusBadRequest {
				t.Fatalf("%s request %d within the limit: status %d body %s, want 400 from the service", path, i+1, w.Code, w.Body.String())
			}
		}
		limited := request("machine-a/new")
		if limited.Code != http.StatusTooManyRequests || limited.Header().Get("Retry-After") != "1" || !strings.Contains(limited.Body.String(), `"rate_limited"`) {
			t.Fatalf("%s request %d: status %d retry-after %q body %s, want 429 rate_limited, Retry-After 1", path, burst+1, limited.Code, limited.Header().Get("Retry-After"), limited.Body.String())
		}
		if w := request("machine-b/1"); w.Code != http.StatusBadRequest {
			t.Fatalf("%s: another machine was limited: status %d", path, w.Code)
		}
	}
}
