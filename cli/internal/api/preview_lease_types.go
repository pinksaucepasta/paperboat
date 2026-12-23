package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

// PreviewLease is a temporary tunnel in one piece: the tunnel, its one target and its lease. It holds no carrier
// credential and no reusable secret.
type PreviewLease = tunnelv1.Leased

// TunnelTarget is the service on the machine a temporary tunnel leads to.
type TunnelTarget = tunnelv1.Target

// PreviewLeaseCreateRequest makes a temporary tunnel: POST /v1/tunnels with a lease.
type PreviewLeaseCreateRequest struct {
	Workspace  string            `json:"workspace,omitempty"`
	Origin     TunnelOriginInput `json:"origin"`
	AccessMode string            `json:"access_mode,omitempty"`
	ExpiresAt  *time.Time        `json:"expires_at,omitempty"`
	Domains    []string          `json:"domains,omitempty"`
	Lease      LeaseOwner        `json:"lease"`
}

// LeaseOwner is who renews a temporary tunnel's lease.
type LeaseOwner struct {
	OwnerMachineID   string `json:"owner_machine_id"`
	OwnerSessionID   string `json:"owner_session_id"`
	OwnerSessionKind string `json:"owner_session_kind"`
}

// MaxPreviewDomains bounds the custom domains of one temporary tunnel; the server decides which are allowed.
const MaxPreviewDomains = 8

var (
	ErrPreviewLeaseInvalid      = errors.New("invalid temporary tunnel")
	ErrPreviewLeaseETagRequired = errors.New("temporary tunnel ETag is required")
)

type previewLeaseCreateResponse struct {
	Lease     *PreviewLease
	Operation *TunnelOperation
}

// UnmarshalJSON takes either answer to a create: the tunnel, or the operation still making it.
func (r *previewLeaseCreateResponse) UnmarshalJSON(raw []byte) error {
	var discriminator struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(raw, &discriminator); err != nil {
		return err
	}
	switch discriminator.Kind {
	case tunnelv1.Kind:
		r.Lease = new(PreviewLease)
		return decodePreviewLease(raw, r.Lease)
	case "operation":
		r.Operation = new(TunnelOperation)
		return decodePreviewLease(raw, r.Operation)
	}
	return fmt.Errorf("%w: unexpected response kind %q", ErrPreviewLeaseInvalid, discriminator.Kind)
}
