package api

import (
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

// TunnelLease is a temporary tunnel in one piece: the tunnel, its one target and its lease. It holds no carrier
// credential and no reusable secret.
type TunnelLease = tunnelv1.Leased

// TunnelTarget is the service on the machine a temporary tunnel leads to.
type TunnelTarget = tunnelv1.Target

// TunnelLeaseCreateRequest makes a temporary tunnel: POST /v1/tunnels with a lease.
type TunnelLeaseCreateRequest struct {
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

// MaxLeaseDomains bounds the custom domains of one temporary tunnel; the server decides which are allowed.
const MaxLeaseDomains = 8

var ErrTunnelLeaseInvalid = errors.New("invalid temporary tunnel")
