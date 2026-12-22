package tunnelv1

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// MakePreviewPermanent turns a preview into a tunnel of the same machine and workspace that keeps its address, access,
// allowed people, IP rules, domains and team shares; only the time limit goes. It passes every check of creating a
// tunnel, in the one transaction that changes anything, so a refusal leaves the preview as it was. An empty name takes
// the first label of the address.
func (s *Service) MakePreviewPermanent(ctx context.Context, request previewtunnelapi.RequestContext, previewID, name string, input MutationInput) (MutationResult, error) {
	if err := s.authorize(request, false, "write"); err != nil {
		return MutationResult{}, err
	}
	if err := validateMutationInput(input, false); err != nil {
		return MutationResult{}, err
	}
	source, err := s.repository.PreviewSource(ctx, request.Actor.AccountID, previewID)
	if err != nil {
		return MutationResult{}, err
	}
	// The tunnel is made in the preview's workspace: a team's API token sees a Personal preview shared with the team, and
	// makes nothing in Personal.
	if pin, pinned := workspace.Pinned(ctx); pinned && pin.TeamID != source.TeamID {
		return MutationResult{}, ErrPreviewNotFound
	}
	switch source.Scheme {
	case "http", "https", "h2c", "unix", "tcp":
	default: // a shared file: no tunnel serves one
		return MutationResult{}, ErrPreviewNotPermanent
	}
	origin := OriginRequest{Scheme: source.Scheme, Address: source.Address}
	if source.HostHeader != "" {
		preserve := false
		origin.HostOverride, origin.PreserveHost = &source.HostHeader, &preserve
	}
	if origin, err = normalizeOriginRequest(origin); err != nil {
		return MutationResult{}, fmt.Errorf("%w: %w", ErrPreviewNotPermanent, err)
	}
	if name == "" {
		address, err := url.Parse(source.Endpoint)
		if err != nil {
			return MutationResult{}, err
		}
		name, _, _ = strings.Cut(address.Hostname(), ".")
	}
	if name, err = validateTunnelName(name); err != nil {
		return MutationResult{}, err
	}
	scope := workspace.Scope{ID: "personal"}
	if source.TeamID != "" {
		scope = workspace.Scope{ID: source.TeamID, TeamID: source.TeamID}
	}
	ctx = workspace.WithContext(ctx, scope)
	if request, err = normalizeRequestContext(request, s.newID); err != nil {
		return MutationResult{}, err
	}
	record := CreateRecord{
		Preview: &source, StableEndpoint: source.Endpoint, AccountID: source.AccountID, HostID: source.MachineID,
		Name: name, AccessMode: source.AccessMode, Origin: origin, IdempotencyKey: input.IdempotencyKey, RequestHash: input.RequestHash,
		ActorID: request.Actor.ActorID, AuditActorID: auditActorIDForActor(request.Actor), ActorType: auditActorType(request.Actor),
		RequestID: request.RequestID, CorrelationID: request.CorrelationID, SourceMachineID: request.Actor.MachineID,
		PublicTCPPortMin: s.publicTCPPortMin, PublicTCPPortMax: s.publicTCPPortMax, NewID: s.newID,
	}
	for prefix, id := range map[string]*string{"operation": &record.OperationID, "tunnel": &record.TunnelID, "event": &record.AuditEventID} {
		if *id, err = s.newID(prefix); err != nil {
			return MutationResult{}, fmt.Errorf("allocate %s identity: %w", prefix, err)
		}
	}
	if record.StableEndpointID, err = s.newEndpointID(); err != nil {
		return MutationResult{}, fmt.Errorf("allocate tunnel endpoint identity: %w", err)
	}
	result, err := s.repository.Create(ctx, record)
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutationView(result, request.RequestID), nil
}

// SettlePreviewHandovers ends the previews whose tunnel has taken over (repository_permanent.go).
func (s *Service) SettlePreviewHandovers(ctx context.Context) error {
	return s.repository.SettlePreviewHandovers(ctx, s.now().UTC())
}
