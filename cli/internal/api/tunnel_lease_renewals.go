package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
	"github.com/pinksaucepasta/paperboat/shared/wirejson"
)

// MaxTunnelLeaseRenewals is the server's batch limit (F21-168).
const MaxTunnelLeaseRenewals = 100

// TunnelLeaseRenewal is one lease of a batch. Renewing twice is harmless, so it needs no idempotency key.
type TunnelLeaseRenewal struct {
	TunnelID       string `json:"tunnel_id"`
	OwnerSessionID string `json:"owner_session_id"`
}

// TunnelLeaseRenewalResult is the outcome of one batch item; Err is its own typed API error.
type TunnelLeaseRenewalResult struct {
	Lease TunnelLease
	Err   error
}

// RenewTunnelLeases renews up to MaxTunnelLeaseRenewals leases of one machine in one request, so
// N temporary tunnels cost ceil(N/100) requests per renewal interval instead of N. Items fail alone; the
// returned error means the whole request failed. batchKey identifies this request (machine proof).
func (c *Client) RenewTunnelLeases(ctx context.Context, items []TunnelLeaseRenewal, batchKey string) ([]TunnelLeaseRenewalResult, error) {
	if len(items) == 0 || len(items) > MaxTunnelLeaseRenewals {
		return nil, fmt.Errorf("%w: a batch renews 1 to %d temporary tunnels", ErrTunnelLeaseInvalid, MaxTunnelLeaseRenewals)
	}
	if err := validateTunnelLeaseIdempotencyKey(batchKey); err != nil {
		return nil, err
	}
	for _, item := range items {
		if !validTunnelID(item.TunnelID) || !validTunnelID(item.OwnerSessionID) {
			return nil, fmt.Errorf("%w: a renewal names its tunnel and owner session", ErrTunnelLeaseInvalid)
		}
	}
	var response struct {
		Results []struct {
			TunnelID string          `json:"tunnel_id"`
			Status   int             `json:"status"`
			ETag     string          `json:"etag"`
			Tunnel   json.RawMessage `json:"tunnel"`
			Error    json.RawMessage `json:"error"`
		} `json:"results"`
	}
	err := c.doRequestMeta(ctx, http.MethodPost, "/v1/tunnel-lease-renewals", struct {
		Renewals []TunnelLeaseRenewal `json:"renewals"`
	}{items}, &response, http.Header{"Idempotency-Key": []string{batchKey}, "Accept-Encoding": []string{"identity"}}, true, nil)
	if err != nil {
		return nil, err
	}
	if len(response.Results) != len(items) {
		return nil, fmt.Errorf("%w: batch answered %d of %d renewals", ErrTunnelLeaseInvalid, len(response.Results), len(items))
	}
	out := make([]TunnelLeaseRenewalResult, len(items))
	for i, item := range items {
		got := response.Results[i]
		if got.TunnelID != item.TunnelID {
			return nil, fmt.Errorf("%w: batch answer order does not match the request", ErrTunnelLeaseInvalid)
		}
		out[i] = renewalResult(item, got.Status, got.ETag, got.Tunnel, got.Error)
	}
	return out, nil
}

func renewalResult(item TunnelLeaseRenewal, status int, etag string, tunnel, errBody json.RawMessage) TunnelLeaseRenewalResult {
	if status != http.StatusOK {
		var detail apiEnvelope
		_ = json.Unmarshal([]byte(`{"error":`+string(errBody)+`}`), &detail)
		return TunnelLeaseRenewalResult{Err: &APIError{Status: status, Code: detail.Error.Code, Message: apiErrorMessageFor(detail.Error.Code, status, detail.Error.Details), ServerMessage: BoundedServerMessage(detail.Error.Message), SupportReference: detail.Error.SupportReference, Details: detail.Error.Details}}
	}
	var renewed TunnelLease
	if err := wirejson.Decode(tunnel, &renewed); err != nil {
		return TunnelLeaseRenewalResult{Err: &ResponseDecodeError{Err: err}}
	}
	renewed.ETag = strings.TrimSpace(etag)
	if err := validateTunnelLease(renewed); err != nil {
		return TunnelLeaseRenewalResult{Err: err}
	}
	if _, err := tunnelLeaseETag(renewed.ID, renewed.ETag); err != nil {
		return TunnelLeaseRenewalResult{Err: err}
	}
	if renewed.ID != item.TunnelID || renewed.OwnerSessionID != item.OwnerSessionID {
		return TunnelLeaseRenewalResult{Err: errors.Join(ErrTunnelLeaseInvalid, errors.New("renewal changed lease identity"))}
	}
	return TunnelLeaseRenewalResult{Lease: renewed}
}

// EndTunnelLease ends a tunnel this machine holds open, with the machine's proof. One that is already gone is ended; one made lasting since
// is refused (tunnel_permanent).
func (c *Client) EndTunnelLease(ctx context.Context, tunnelID string, generation int64, idempotencyKey string) error {
	if !validTunnelID(tunnelID) || generation < 1 {
		return ErrTunnelLeaseInvalid
	}
	if err := validateTunnelLeaseIdempotencyKey(idempotencyKey); err != nil {
		return err
	}
	etag := fmt.Sprintf(`"ptv1:%s:%s:%d"`, tunnelv1.Kind, base64.RawURLEncoding.EncodeToString([]byte(tunnelID)), generation)
	var ended json.RawMessage
	err := c.doRequestMeta(WithHostProof(ctx), http.MethodDelete, "/v1/tunnels/"+url.PathEscape(tunnelID), nil, &ended, http.Header{
		"If-Match": []string{etag}, "Idempotency-Key": []string{idempotencyKey}, "Accept-Encoding": []string{"identity"}, tunnelv1.EndLeaseHeader: []string{"1"},
	}, true, nil)
	var refusal *APIError
	if errors.As(err, &refusal) && refusal.Status == http.StatusNotFound {
		return nil
	}
	return err
}
