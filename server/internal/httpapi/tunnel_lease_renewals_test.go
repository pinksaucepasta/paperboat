package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
)

// renewalAPI renews every lease except those listed in stale, which fail like a lease that changed.
type renewalAPI struct {
	*fakeTunnelLeaseAPI
	stale   map[string]bool
	renewed []string
	owners  []string
	mu      sync.Mutex
	delay   time.Duration
	running int
	peak    int
}

func (f *renewalAPI) Renew(_ context.Context, _ tunnelapi.RequestContext, id, ownerSessionID string) (tunnellease.LeaseResult, error) {
	f.mu.Lock()
	f.renewed = append(f.renewed, id)
	f.owners = append(f.owners, ownerSessionID)
	f.running++
	f.peak = max(f.peak, f.running)
	f.mu.Unlock()
	time.Sleep(f.delay)
	f.mu.Lock()
	f.running--
	f.mu.Unlock()
	if f.stale[id] {
		return tunnellease.LeaseResult{}, tunnelstore.ErrGenerationConflict
	}
	return tunnellease.LeaseResult{Tunnel: tunnellease.Tunnel{ID: id}, ETag: renewalETag(id, 2)}, nil
}

func renewalETag(id string, generation int64) string {
	return fmt.Sprintf(`"ptv1:tunnel:%s:%d"`, base64.RawURLEncoding.EncodeToString([]byte(id)), generation)
}

func renewalBody(ids ...string) string {
	items := make([]string, len(ids))
	for i, id := range ids {
		items[i] = fmt.Sprintf(`{"tunnel_id":%q,"owner_session_id":"session_1"}`, id)
	}
	return `{"renewals":[` + strings.Join(items, ",") + `]}`
}

func renewalRequest(body string) *http.Request {
	request := tunnelLeaseHandlerRequest(http.MethodPost, "/v1/tunnel-lease-renewals", body)
	request.Header.Set("Idempotency-Key", "batch_1")
	return request
}

type renewalResponse struct {
	Data struct {
		Results []struct {
			TunnelID string          `json:"tunnel_id"`
			Status   int             `json:"status"`
			ETag     string          `json:"etag"`
			Error    json.RawMessage `json:"error"`
		} `json:"results"`
	} `json:"data"`
}

func TestTunnelLeaseRenewBatchRenewsEachLeaseAndKeepsOrder(t *testing.T) {
	service := &renewalAPI{fakeTunnelLeaseAPI: &fakeTunnelLeaseAPI{}, stale: map[string]bool{"prv_2": true}}
	recorder := httptest.NewRecorder()
	tunnelLeaseRenewBatch(service, nil).ServeHTTP(recorder, renewalRequest(renewalBody("prv_1", "prv_2", "prv_3")))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var response renewalResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	got := response.Data.Results
	if len(got) != 3 || got[0].TunnelID != "prv_1" || got[1].TunnelID != "prv_2" || got[2].TunnelID != "prv_3" {
		t.Fatalf("results = %+v", got)
	}
	if got[0].Status != 200 || got[0].ETag != renewalETag("prv_1", 2) || got[2].Status != 200 {
		t.Fatalf("renewed items = %+v / %+v", got[0], got[2])
	}
	// A stale lease fails alone with the error the single endpoint writes for it.
	single := httptest.NewRecorder()
	writeTunnelError(single, renewalRequest("{}"), tunnelstore.ErrGenerationConflict)
	var wantEnvelope struct {
		Error json.RawMessage `json:"error"`
	}
	_ = json.Unmarshal(single.Body.Bytes(), &wantEnvelope)
	if got[1].Status != http.StatusPreconditionFailed || string(got[1].Error) != string(wantEnvelope.Error) || !strings.Contains(string(got[1].Error), "generation_conflict") {
		t.Fatalf("stale item = %+v, want status 412 with %s", got[1], wantEnvelope.Error)
	}
	if !slices.Equal(service.owners, []string{"session_1", "session_1", "session_1"}) {
		t.Fatalf("item owners = %v", service.owners)
	}
}

func TestTunnelLeaseRenewBatchRefusesBadBatches(t *testing.T) {
	ids := make([]string, MaxTunnelLeaseRenewals+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("prv_%d", i)
	}
	for name, body := range map[string]string{
		"empty":     `{"renewals":[]}`,
		"too many":  renewalBody(ids...),
		"duplicate": renewalBody("prv_1", "prv_1"),
		"unknown":   `{"renewals":[],"extra":1}`,
	} {
		service := &renewalAPI{fakeTunnelLeaseAPI: &fakeTunnelLeaseAPI{}}
		recorder := httptest.NewRecorder()
		tunnelLeaseRenewBatch(service, nil).ServeHTTP(recorder, renewalRequest(body))
		if recorder.Code != http.StatusBadRequest || len(service.renewed) != 0 {
			t.Fatalf("%s: status = %d renewed %v body = %s", name, recorder.Code, service.renewed, recorder.Body.String())
		}
	}
	// The limit itself is accepted.
	service := &renewalAPI{fakeTunnelLeaseAPI: &fakeTunnelLeaseAPI{}}
	recorder := httptest.NewRecorder()
	tunnelLeaseRenewBatch(service, nil).ServeHTTP(recorder, renewalRequest(renewalBody(ids[:MaxTunnelLeaseRenewals]...)))
	if recorder.Code != http.StatusOK || len(service.renewed) != MaxTunnelLeaseRenewals {
		t.Fatalf("100 items: status = %d renewed %d", recorder.Code, len(service.renewed))
	}
}

func TestTunnelLeaseRenewBatchBindsTheMachineProofToTheBatch(t *testing.T) {
	body := renewalBody("prv_1", "prv_2")
	service := &renewalAPI{fakeTunnelLeaseAPI: &fakeTunnelLeaseAPI{}}
	verifier := validLeaseMachineVerifier()
	request := machineLeaseMutationRequest(http.MethodPost, "/v1/tunnel-lease-renewals", body)
	request.Header.Del("If-Match")
	recorder := httptest.NewRecorder()
	tunnelLeaseRenewBatch(service, verifier).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || len(service.renewed) != 2 {
		t.Fatalf("status = %d renewed %v body = %s", recorder.Code, service.renewed, recorder.Body.String())
	}
	if verifier.method != http.MethodPost || verifier.path != "/v1/tunnel-lease-renewals" || string(verifier.body) != body {
		t.Fatalf("proof binding = %q %q %q", verifier.method, verifier.path, verifier.body)
	}

	service = &renewalAPI{fakeTunnelLeaseAPI: &fakeTunnelLeaseAPI{}}
	request = machineLeaseMutationRequest(http.MethodPost, "/v1/tunnel-lease-renewals", body)
	request.Header.Set("Idempotency-Key", "other_batch") // proof says op_1
	recorder = httptest.NewRecorder()
	tunnelLeaseRenewBatch(service, validLeaseMachineVerifier()).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized || len(service.renewed) != 0 {
		t.Fatalf("wrong batch key: status = %d renewed %v", recorder.Code, service.renewed)
	}
}

// F21-168: a batch of 100 renewals that each take 50 ms finishes in about a second (a few at a time), in request
// order, never with more than the worker bound at once.
func TestTunnelLeaseRenewBatchRunsItemsConcurrentlyWithinTheBound(t *testing.T) {
	ids := make([]string, MaxTunnelLeaseRenewals)
	for i := range ids {
		ids[i] = fmt.Sprintf("prv_%d", i)
	}
	service := &renewalAPI{fakeTunnelLeaseAPI: &fakeTunnelLeaseAPI{}, delay: 50 * time.Millisecond, stale: map[string]bool{"prv_7": true}}
	recorder := httptest.NewRecorder()
	started := time.Now()
	tunnelLeaseRenewBatch(service, nil).ServeHTTP(recorder, renewalRequest(renewalBody(ids...)))
	took := time.Since(started)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if took > 3*time.Second {
		t.Fatalf("100 renewals of 50 ms took %s; run in turn they take 5 s, with %d workers about %s", took, tunnelLeaseRenewalWorkers, 50*time.Millisecond*100/tunnelLeaseRenewalWorkers)
	}
	if service.peak < 2 || service.peak > tunnelLeaseRenewalWorkers {
		t.Fatalf("peak concurrency %d, want between 2 and %d", service.peak, tunnelLeaseRenewalWorkers)
	}
	var response renewalResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil || len(response.Data.Results) != len(ids) {
		t.Fatalf("results %d err %v", len(response.Data.Results), err)
	}
	for i, got := range response.Data.Results {
		want := http.StatusOK
		if ids[i] == "prv_7" {
			want = http.StatusPreconditionFailed
		}
		if got.TunnelID != ids[i] || got.Status != want {
			t.Fatalf("result %d = %+v, want %s with status %d", i, got, ids[i], want)
		}
	}
}
