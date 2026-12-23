package preview

import (
	"context"
	"fmt"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// APILeaseClient adapts the authenticated Paperboat client to the foreground
// session lifecycle. Carrier credentials remain inside the host connector and
// are never copied into the preview lease model.
type APILeaseClient struct {
	client  *api.Client
	renewer *renewBatcher
}

func NewAPILeaseClient(client *api.Client) (*APILeaseClient, error) {
	if client == nil {
		return nil, fmt.Errorf("%w: API client is required", ErrSessionInvalid)
	}
	c := &APILeaseClient{client: client}
	c.renewer = newRenewBatcher(client.RenewPreviewLeases)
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
	lease, err := c.client.CreatePreviewLease(ctx, api.PreviewLeaseCreateRequest{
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

func (c *APILeaseClient) Renew(ctx context.Context, lease Lease, _ string) (Lease, error) {
	if c == nil || c.client == nil {
		return Lease{}, fmt.Errorf("%w: API client is required", ErrSessionInvalid)
	}
	renewed, err := c.renewer.renew(ctx, api.PreviewLeaseRenewal{Lease: LeaseToAPI(lease), OwnerSessionID: lease.OwnerSessionID})
	if err != nil {
		return Lease{}, err
	}
	result := LeaseFromAPI(renewed)
	// Renew responses are resource projections and therefore do not repeat
	// the immutable create operation. Preserve it across the in-memory lease
	// update so a later carrier attachment remains bound to that operation.
	result.CreateOperationID = lease.CreateOperationID
	return result, nil
}

func (c *APILeaseClient) Stop(ctx context.Context, lease Lease, idempotencyKey string) error {
	if c == nil || c.client == nil {
		return fmt.Errorf("%w: API client is required", ErrSessionInvalid)
	}
	_, err := c.client.StopPreviewLease(ctx, LeaseToAPI(lease), idempotencyKey)
	return err
}

// Get reads the current server-owned lease projection. It is intentionally a
// separate read surface from LeaseClient: foreground CLI observers may use a
// client-session bearer for reads while LeaseClient mutations continue to use
// the renewable machine proof.
func (c *APILeaseClient) Get(ctx context.Context, previewID string) (Lease, error) {
	if c == nil || c.client == nil {
		return Lease{}, fmt.Errorf("%w: API client is required", ErrSessionInvalid)
	}
	lease, err := c.client.GetPreviewLease(ctx, previewID)
	if err != nil {
		return Lease{}, err
	}
	return LeaseFromAPI(lease), nil
}

// LeaseFromAPI is the daemon's view of a temporary tunnel.
func LeaseFromAPI(value api.PreviewLease) Lease {
	lease := Lease{
		ID: value.ID, AccountID: value.AccountID, ActorID: value.ActorID,
		OwnerMachineID: value.OwnerMachineID, OwnerSessionID: value.OwnerSessionID, OwnerSessionKind: value.OwnerSessionKind,
		Target: LeaseTarget{Scheme: value.Target.Scheme, Address: value.Target.Address, HostHeader: value.Target.HostHeader}, AccessMode: value.AccessMode,
		Endpoint: value.Endpoint, EndpointState: value.EndpointState, DomainCount: len(value.Domains), LeaseDeadline: value.LeaseDeadline,
		UserDeadline: value.UserDeadline, State: value.State, AllocationState: value.AllocationState,
		EdgeState: value.EdgeState, OriginState: value.OriginState, CreatedAt: value.CreatedAt,
		LastRenewedAt: value.LastRenewedAt, CreateOperationID: value.CreateOperationID, ETag: value.ETag, EffectiveAccess: value.EffectiveAccess, UpgradeURL: value.UpgradeURL, Permanent: value.Permanent,
	}
	lease.Generation = leaseGenerationForID(lease.ID, lease.ETag)
	return lease
}

// LeaseToAPI is the document LeaseFromAPI read.
func LeaseToAPI(value Lease) api.PreviewLease {
	return api.PreviewLease{
		ID: value.ID, AccountID: value.AccountID, ActorID: value.ActorID,
		OwnerMachineID: value.OwnerMachineID, OwnerSessionID: value.OwnerSessionID, OwnerSessionKind: value.OwnerSessionKind,
		Target: api.TunnelTarget{Scheme: value.Target.Scheme, Address: value.Target.Address, HostHeader: value.Target.HostHeader}, AccessMode: value.AccessMode,
		Endpoint: value.Endpoint, EndpointState: value.EndpointState, LeaseDeadline: value.LeaseDeadline,
		UserDeadline: value.UserDeadline, State: value.State, AllocationState: value.AllocationState,
		EdgeState: value.EdgeState, OriginState: value.OriginState, CreatedAt: value.CreatedAt,
		LastRenewedAt: value.LastRenewedAt, CreateOperationID: value.CreateOperationID, ETag: value.ETag, EffectiveAccess: value.EffectiveAccess, UpgradeURL: value.UpgradeURL, Permanent: value.Permanent,
		Generation: value.Generation,
	}
}

func (r LeaseRequest) owner() api.LeaseOwner {
	return api.LeaseOwner{OwnerMachineID: r.OwnerMachineID, OwnerSessionID: r.OwnerSessionID, OwnerSessionKind: r.OwnerSessionKind}
}

func (t LeaseTarget) origin() api.TunnelOriginInput {
	origin := api.TunnelOriginInput{Scheme: t.Scheme, Address: t.Address}
	if t.HostHeader != "" {
		origin.HostOverride = &t.HostHeader
	}
	return origin
}

var _ LeaseClient = (*APILeaseClient)(nil)
var _ LeaseReader = (*APILeaseClient)(nil)
