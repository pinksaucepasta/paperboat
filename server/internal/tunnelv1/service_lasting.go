package tunnelv1

import (
	"context"
	"fmt"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelapi"
)

// MakeLasting takes the time limit off a temporary tunnel (repository_lasting.go). A refusal leaves it as it was.
func (s *Service) MakeLasting(ctx context.Context, request previewtunnelapi.RequestContext, tunnelID, name string, input MutationInput) (MutationResult, error) {
	if err := s.authorize(request, false, "write"); err != nil {
		return MutationResult{}, err
	}
	if err := validateMutationInput(input, false); err != nil {
		return MutationResult{}, err
	}
	var err error
	if strings.TrimSpace(name) != "" {
		if name, err = validateTunnelName(name); err != nil {
			return MutationResult{}, err
		}
	}
	if request, err = normalizeRequestContext(request, s.newID); err != nil {
		return MutationResult{}, err
	}
	record := LastingRecord{
		TunnelID: tunnelID, Name: strings.TrimSpace(name), IdempotencyKey: input.IdempotencyKey, RequestHash: input.RequestHash,
		Account: request.Actor.AccountID, ActorID: request.Actor.ActorID, AuditActorID: auditActorIDForActor(request.Actor), ActorType: auditActorType(request.Actor),
		RequestID: request.RequestID, CorrelationID: request.CorrelationID, SourceMachineID: request.Actor.MachineID,
	}
	for prefix, id := range map[string]*string{"operation": &record.OperationID, "event": &record.AuditEventID} {
		if *id, err = s.newID(prefix); err != nil {
			return MutationResult{}, fmt.Errorf("allocate %s identity: %w", prefix, err)
		}
	}
	result, err := s.repository.MakeLasting(ctx, record)
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutationView(result, request.RequestID), nil
}

// SettleLasting ends the temporary routes of tunnels made lasting once those are served (repository_lasting.go).
func (s *Service) SettleLasting(ctx context.Context) error {
	return s.repository.SettleLasting(ctx, s.now().UTC())
}
