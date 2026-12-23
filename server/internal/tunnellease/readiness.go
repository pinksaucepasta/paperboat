package tunnellease

import (
	"context"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"strings"
)

// GetMachineReadiness is an exact owner read, including terminal states so the
// publisher can finish cleanup. No user management or unrelated machine grant
// can substitute for the machine identity that owns this temporary tunnel.
func (s *Service) GetMachineReadiness(ctx context.Context, request tunnelapi.RequestContext, leased string) (LeaseResult, error) {
	if request.Actor.MachineID == "" || strings.TrimSpace(leased) == "" {
		return LeaseResult{}, ErrOwnerDenied
	}
	if err := s.authorize(request, "read"); err != nil {
		return LeaseResult{}, err
	}
	request, err := s.machineLeaseRequest(ctx, request, leased)
	if err != nil {
		return LeaseResult{}, err
	}
	lease, err := s.repository.GetTunnelLeaseV1(ctx, request.Actor.AccountID, leased)
	if err != nil {
		return LeaseResult{}, err
	}
	if lease.OwnerMachineID != request.Actor.MachineID {
		return LeaseResult{}, ErrOwnerDenied
	}
	view, err := s.leaseView(ctx, lease)
	if err != nil {
		return LeaseResult{}, err
	}
	return LeaseResult{Tunnel: view, ETag: tunnelapi.ETag(Kind, lease.ID, lease.Generation)}, nil
}
