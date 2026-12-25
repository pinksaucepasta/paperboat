package tunnellease

import (
	"context"
	"errors"
	"fmt"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// APILeaseClient adapts the authenticated Paperboat client to the foreground
// session lifecycle. Carrier credentials remain inside the host connector and
// are never copied into the tunnel lease model.
type APILeaseClient struct {
	client  *api.Client
	renewer *renewBatcher
}

func NewAPILeaseClient(client *api.Client) (*APILeaseClient, error) {
	if client == nil {
		return nil, fmt.Errorf("%w: API client is required", ErrSessionInvalid)
	}
	c := &APILeaseClient{client: client}
	c.renewer = newRenewBatcher(client.RenewTunnelLeases)
	return c, nil
}

func (c *APILeaseClient) Create(ctx context.Context, request LeaseRequest) (Lease, error) {
	return c.CreateWithDomains(ctx, request, nil)
}

// CreateWithDomains creates the tunnel with its custom domains.
func (c *APILeaseClient) CreateWithDomains(ctx context.Context, request LeaseRequest, domains []string) (Lease, error) {
	if c == nil || c.client == nil {
		return Lease{}, fmt.Errorf("%w: API client is required", ErrSessionInvalid)
	}
	lease, err := c.client.CreateTunnelLease(ctx, api.TunnelLeaseCreateRequest{
		Lease:      request.owner(),
		Origin:     request.Target.origin(),
		AccessMode: request.AccessMode,
		ExpiresAt:  request.UserDeadline,
		Domains:    domains,
	}, request.IdempotencyKey)
	if err != nil {
		return Lease{}, err
	}
	return LeaseFromAPI(lease), nil
}

// RenewLease renews one lease of this machine, in one request with the others that are due.
func (c *APILeaseClient) RenewLease(ctx context.Context, tunnelID, ownerSessionID string) (LeaseTerm, error) {
	renewed, err := c.renewer.renew(ctx, api.TunnelLeaseRenewal{TunnelID: tunnelID, OwnerSessionID: ownerSessionID})
	var refusal *api.APIError
	if errors.As(err, &refusal) && refusal.Code == "tunnel_permanent" {
		return LeaseTerm{}, errors.Join(ErrLeasePermanent, err)
	}
	if err != nil {
		return LeaseTerm{}, err
	}
	return LeaseTerm{Generation: renewed.Generation, LeaseDeadline: renewed.LeaseDeadline, UserDeadline: renewed.UserDeadline}, nil
}

// EndLease ends a tunnel this machine holds, with the machine's own proof.
func (c *APILeaseClient) EndLease(ctx context.Context, tunnelID string, generation int64, idempotencyKey string) error {
	return c.client.EndTunnelLease(ctx, tunnelID, generation, idempotencyKey)
}

func (c *APILeaseClient) Stop(ctx context.Context, lease Lease, idempotencyKey string) error {
	if c == nil || c.client == nil {
		return fmt.Errorf("%w: API client is required", ErrSessionInvalid)
	}
	return c.client.EndTunnelLease(ctx, lease.ID, lease.Generation, idempotencyKey)
}

// Get reads the current server-owned lease projection. It is intentionally a
// separate read surface from LeaseClient: foreground CLI observers may use a
// client-session bearer for reads while LeaseClient mutations continue to use
// the renewable machine proof.
func (c *APILeaseClient) Get(ctx context.Context, tunnelID string) (Lease, error) {
	if c == nil || c.client == nil {
		return Lease{}, fmt.Errorf("%w: API client is required", ErrSessionInvalid)
	}
	lease, err := c.client.GetTunnelLease(ctx, tunnelID)
	if err != nil {
		return Lease{}, err
	}
	return LeaseFromAPI(lease), nil
}

// LeaseFromAPI is the daemon's view of a temporary tunnel.
func LeaseFromAPI(value api.TunnelLease) Lease {
	return Lease{
		ID: value.ID, AccountID: value.AccountID, ActorID: value.ActorID,
		OwnerMachineID: value.OwnerMachineID, OwnerSessionID: value.OwnerSessionID, OwnerSessionKind: value.OwnerSessionKind,
		Target: LeaseTarget{Scheme: value.Target.Scheme, Address: value.Target.Address, HostHeader: value.Target.HostHeader}, AccessMode: value.AccessMode,
		Endpoint: value.Endpoint, EndpointState: value.EndpointState, DomainCount: len(value.Domains), LeaseDeadline: value.LeaseDeadline,
		UserDeadline: value.UserDeadline, State: value.State, CreatedAt: value.CreatedAt,
		LastRenewedAt: value.LastRenewedAt, CreateOperationID: value.CreateOperationID, ETag: value.ETag, EffectiveAccess: value.EffectiveAccess, UpgradeURL: value.UpgradeURL, OpenToAccessRules: value.OpenToAccessRules, Generation: value.Generation,
	}
}

// LeaseToAPI is the document LeaseFromAPI read.
func LeaseToAPI(value Lease) api.TunnelLease {
	return api.TunnelLease{
		ID: value.ID, AccountID: value.AccountID, ActorID: value.ActorID,
		OwnerMachineID: value.OwnerMachineID, OwnerSessionID: value.OwnerSessionID, OwnerSessionKind: value.OwnerSessionKind,
		Target: value.Target.wire(), AccessMode: value.AccessMode,
		Endpoint: value.Endpoint, EndpointState: value.EndpointState, LeaseDeadline: value.LeaseDeadline,
		UserDeadline: value.UserDeadline, State: value.State, CreatedAt: value.CreatedAt,
		LastRenewedAt: value.LastRenewedAt, CreateOperationID: value.CreateOperationID, ETag: value.ETag, EffectiveAccess: value.EffectiveAccess, UpgradeURL: value.UpgradeURL, OpenToAccessRules: value.OpenToAccessRules,
		Generation: value.Generation,
	}
}

func (r LeaseRequest) owner() api.LeaseOwner {
	return api.LeaseOwner{OwnerMachineID: r.OwnerMachineID, OwnerSessionID: r.OwnerSessionID, OwnerSessionKind: r.OwnerSessionKind}
}

func (t LeaseTarget) wire() api.TunnelTarget {
	return api.TunnelTarget{Scheme: t.Scheme, Address: t.Address, HostHeader: t.HostHeader}
}

func (t LeaseTarget) origin() api.TunnelOriginInput {
	origin := api.TunnelOriginInput{Scheme: t.Scheme, Address: t.Address}
	if t.HostHeader != "" {
		origin.HostOverride = &t.HostHeader
	}
	return origin
}

var _ LeaseClient = (*APILeaseClient)(nil)
var _ LeaseKeeping = (*APILeaseClient)(nil)
var _ LeaseReader = (*APILeaseClient)(nil)
