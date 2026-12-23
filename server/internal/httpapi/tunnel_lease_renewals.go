package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"

	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// MaxTunnelLeaseRenewals bounds one batch: a machine renews all of its temporary tunnels in
// ceil(N/100) requests instead of N (F21-168).
const MaxTunnelLeaseRenewals = 100

// tunnelLeaseRenewalWorkers is how many items of one batch run at once.
const tunnelLeaseRenewalWorkers = 8

type tunnelLeaseRenewalItem struct {
	TunnelID       string `json:"tunnel_id"`
	OwnerSessionID string `json:"owner_session_id"`
}

type tunnelLeaseRenewalResult struct {
	TunnelID string          `json:"tunnel_id"`
	Status   int             `json:"status"`
	ETag     string          `json:"etag,omitempty"`
	Tunnel   any             `json:"tunnel,omitempty"`
	Error    json.RawMessage `json:"error,omitempty"`
}

// tunnelLeaseRenewBatch renews many leases owned by one authenticated machine. Each item is
// exactly one single-lease renewal, so one stale lease never fails the others.
func tunnelLeaseRenewBatch(service TunnelLeaseAPI, identities machineRequestVerifier) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		batchKey, err := tunnelapi.ParseIdempotencyKey(r.Header)
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		raw, ok := readTunnelRequestBody(w, r)
		if !ok {
			return
		}
		var body struct {
			Renewals []tunnelLeaseRenewalItem `json:"renewals"`
		}
		if !decodeTunnelJSON(raw, &body) {
			writeTunnelError(w, r, fmt.Errorf("%w: invalid renewals document", tunnellease.ErrInvalidInput))
			return
		}
		if err := validateTunnelLeaseRenewals(body.Renewals); err != nil {
			writeTunnelError(w, r, err)
			return
		}
		requestContext, ok := tunnelMutationRequest(w, r, raw, batchKey, identities)
		if !ok {
			return
		}
		// Items are independent single renewals, each in its own transaction. Run in turn, 100 of them took the whole
		// 15 s request timeout on staging (about 150 ms each), so batches ended with timed-out items and temporary tunnels
		// lost their owner (F21-168); a few at a time they finish in seconds.
		results := make([]tunnelLeaseRenewalResult, len(body.Renewals))
		var wg sync.WaitGroup
		slots := make(chan struct{}, tunnelLeaseRenewalWorkers)
		for i, item := range body.Renewals {
			slots <- struct{}{}
			wg.Add(1)
			go func() {
				defer safego.Report()
				defer func() { <-slots; wg.Done() }()
				results[i] = renewTunnelLeaseItem(r, service, requestContext, item)
			}()
		}
		wg.Wait()
		w.Header().Set("Cache-Control", "no-store, no-transform")
		writeJSON(w, http.StatusOK, SuccessResponse{Data: struct {
			Results []tunnelLeaseRenewalResult `json:"results"`
		}{Results: results}})
	}
}

func validateTunnelLeaseRenewals(items []tunnelLeaseRenewalItem) error {
	if len(items) == 0 || len(items) > MaxTunnelLeaseRenewals {
		return fmt.Errorf("%w: a batch renews 1 to %d temporary tunnels", tunnellease.ErrInvalidInput, MaxTunnelLeaseRenewals)
	}
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		if _, dup := seen[item.TunnelID]; dup || item.TunnelID == "" {
			return fmt.Errorf("%w: each temporary tunnel appears once in a batch", tunnellease.ErrInvalidInput)
		}
		seen[item.TunnelID] = struct{}{}
	}
	return nil
}

func renewTunnelLeaseItem(r *http.Request, service TunnelLeaseAPI, requestContext tunnelapi.RequestContext, item tunnelLeaseRenewalItem) tunnelLeaseRenewalResult {
	fail := func(err error) tunnelLeaseRenewalResult {
		rec := &bufferedResponse{header: http.Header{}, status: http.StatusOK}
		writeTunnelError(rec, r, err)
		// The writer's body is the {"error":{...}} envelope; the item carries the inner object.
		var envelope struct {
			Error json.RawMessage `json:"error"`
		}
		_ = json.Unmarshal(rec.body.Bytes(), &envelope)
		return tunnelLeaseRenewalResult{TunnelID: item.TunnelID, Status: rec.status, Error: envelope.Error}
	}
	result, err := service.Renew(r.Context(), requestContext, item.TunnelID, item.OwnerSessionID)
	if err != nil {
		return fail(err)
	}
	return tunnelLeaseRenewalResult{TunnelID: item.TunnelID, Status: http.StatusOK, ETag: result.ETag, Tunnel: result.Tunnel}
}

// bufferedResponse captures the error body writeTunnelError would send for one item.
type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *bufferedResponse) Header() http.Header         { return b.header }
func (b *bufferedResponse) Write(p []byte) (int, error) { return b.body.Write(p) }
func (b *bufferedResponse) WriteHeader(status int)      { b.status = status }
