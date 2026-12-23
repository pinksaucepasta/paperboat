package server

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
)

const maxLeaseDispatchBytes = 32 << 10

// LeaseDispatcher is the canonical dashboard-to-machine foreground temporary tunnel
// boundary. The durable lease is created by paperboat-server before this is
// called; a dispatcher must never allocate a second lease or endpoint.
type LeaseDispatcher interface {
	Dispatch(context.Context, tunnellease.DispatchAuthorization, tunnellease.DispatchRequest) (tunnellease.DispatchOutcome, error)
}

type LeaseDispatchHandlerConfig struct {
	Authorizer   AuthorizerFactory
	Dispatcher   LeaseDispatcher
	MachineID    string
	Now          func() time.Time
	Capabilities CapabilityGate
}

func NewLeaseDispatchHandler(config LeaseDispatchHandlerConfig) (http.Handler, error) {
	config.MachineID = strings.TrimSpace(config.MachineID)
	if config.Authorizer == nil || config.Dispatcher == nil || config.MachineID == "" {
		return nil, errors.New("invalid tunnel dispatch handler configuration")
	}
	if config.Now == nil {
		config.Now = serverclock.Now
	}
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost {
			rejectLeaseDispatch(writer, http.StatusMethodNotAllowed, "method")
			return
		}
		if contentType := strings.TrimSpace(strings.Split(request.Header.Get("Content-Type"), ";")[0]); contentType != "application/json" {
			rejectLeaseDispatch(writer, http.StatusUnsupportedMediaType, "content_type")
			return
		}
		body, readErr := io.ReadAll(io.LimitReader(request.Body, maxLeaseDispatchBytes+1))
		if readErr != nil || len(body) > maxLeaseDispatchBytes {
			rejectLeaseDispatch(writer, http.StatusRequestEntityTooLarge, "body_limit")
			return
		}
		var input tunnellease.DispatchRequest
		if decodeStrict(body, &input) != nil {
			rejectLeaseDispatch(writer, http.StatusBadRequest, "body_decode")
			return
		}
		if _, err := input.Validate(config.MachineID, config.Now()); err != nil {
			rejectLeaseDispatch(writer, http.StatusBadRequest, "request_validation")
			return
		}
		token, ok := bearerToken(request.Header.Values("Authorization"))
		if !ok {
			rejectLeaseDispatch(writer, http.StatusUnauthorized, "bearer")
			return
		}
		authorizer, err := config.Authorizer(token)
		if err != nil {
			rejectLeaseDispatch(writer, http.StatusUnauthorized, "authorizer")
			return
		}
		if closer, ok := authorizer.(interface{ CloseAuthorization() }); ok {
			defer closer.CloseAuthorization()
		}
		authorized, err := authorizer.Authorize(request.Context(), protocol.Frame{Type: "request", Version: protocol.ProtocolVersion, OperationID: input.OperationID, Capability: "tunnel.launch.v1"})
		if err != nil || authorized.MachineID != config.MachineID {
			rejectLeaseDispatch(writer, http.StatusForbidden, "authorization")
			return
		}
		claims, ok := authorized.Value.(auth.Claims)
		if !ok {
			rejectLeaseDispatch(writer, http.StatusForbidden, "claims")
			return
		}
		if config.Capabilities != nil && !config.Capabilities.Enabled("tunnel.launch.v1") {
			rejectLeaseDispatch(writer, http.StatusConflict, "capability_disabled")
			return
		}
		dispatchAuthorization, err := leaseDispatchAuthorization(claims, input)
		if err != nil {
			rejectLeaseDispatch(writer, http.StatusForbidden, "claim_binding")
			return
		}
		outcome, err := config.Dispatcher.Dispatch(request.Context(), dispatchAuthorization, input)
		if err != nil {
			writeLeaseDispatchError(writer, err)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		writer.Header().Set("Cache-Control", "no-store")
		status := http.StatusAccepted
		if outcome.State == "ready" {
			status = http.StatusOK
		}
		writer.WriteHeader(status)
		_ = json.NewEncoder(writer).Encode(outcome)
	}), nil
}

func rejectLeaseDispatch(writer http.ResponseWriter, status int, stage string) {
	log.Printf("tunnel dispatch request rejected stage=%s status=%d", stage, status)
	writer.WriteHeader(status)
}

func leaseDispatchAuthorization(claims auth.Claims, request tunnellease.DispatchRequest) (tunnellease.DispatchAuthorization, error) {
	if claims.CredentialClass != "tunnel_launch" || claims.AccountID == "" || claims.ActorID == "" || claims.MachineID == "" || claims.OwnerSessionID == "" || claims.TunnelID == "" || claims.OperationID == "" || claims.ExpectedGeneration < 1 || claims.IdempotencyKey == "" || claims.RequestID == "" || claims.CorrelationID == "" || claims.RequestHash == "" || claims.ExpiresAt <= 0 {
		return tunnellease.DispatchAuthorization{}, errors.New("tunnel dispatch authorization is incomplete")
	}
	if claims.Subject != claims.ActorID || claims.UserID != claims.ActorID ||
		claims.AccountID != request.AccountID || claims.ActorID != request.ActorID || claims.MachineID != request.OwnerMachineID ||
		claims.OwnerSessionID != request.OwnerSessionID || claims.OwnerSessionKind != request.OwnerSessionKind || claims.TunnelID != request.TunnelID || claims.OperationID != request.OperationID ||
		claims.TargetScheme != request.Target.Scheme || claims.TargetAddress != request.Target.Address || claims.AccessMode != request.AccessMode ||
		claims.Endpoint != request.Endpoint || claims.LeaseDeadline != request.LeaseDeadline.UTC().Unix() ||
		!matchingDispatchDeadline(claims.UserDeadline, request.UserDeadline) || claims.LeaseETag != request.LeaseETag ||
		claims.State != request.State || claims.AllocationState != request.AllocationState || claims.EdgeState != request.EdgeState || claims.OriginState != request.OriginState ||
		claims.CreatedAt != request.CreatedAt.UTC().Unix() || claims.LastRenewedAt != request.LastRenewedAt.UTC().Unix() ||
		claims.ExpectedGeneration != request.ExpectedGeneration || claims.IdempotencyKey != request.IdempotencyKey ||
		claims.RequestID != request.RequestID || claims.CorrelationID != request.CorrelationID || claims.RequestHash != request.RequestHash {
		return tunnellease.DispatchAuthorization{}, errors.New("tunnel dispatch authorization does not match request")
	}
	return tunnellease.DispatchAuthorization{
		AccountID: claims.AccountID, ActorID: claims.ActorID, MachineID: claims.MachineID,
		OwnerSessionID: claims.OwnerSessionID, OwnerSessionKind: claims.OwnerSessionKind, TunnelID: claims.TunnelID, OperationID: claims.OperationID,
		ExpectedGeneration: claims.ExpectedGeneration, IdempotencyKey: claims.IdempotencyKey,
		RequestID: claims.RequestID, CorrelationID: claims.CorrelationID, RequestHash: claims.RequestHash,
		ExpiresAt: time.Unix(claims.ExpiresAt, 0).UTC(),
	}, nil
}

func matchingDispatchDeadline(claimed *int64, requested *time.Time) bool {
	if claimed == nil || requested == nil {
		return claimed == nil && requested == nil
	}
	return *claimed == requested.UTC().Unix()
}

func writeLeaseDispatchError(writer http.ResponseWriter, err error) {
	status, code, retryable := http.StatusConflict, "tunnel_dispatch_rejected", false
	switch {
	case errors.Is(err, tunnellease.ErrDispatchUnavailable):
		status, code, retryable = http.StatusServiceUnavailable, "tunnel_dispatch_unavailable", true
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		status, code, retryable = http.StatusGatewayTimeout, "tunnel_dispatch_uncertain", true
	case errors.Is(err, tunnellease.ErrDispatchInvalid):
		status, code = http.StatusForbidden, "tunnel_dispatch_binding_invalid"
	case errors.Is(err, tunnellease.ErrDispatchConflict), errors.Is(err, tunnellease.ErrSessionConflict):
		status, code = http.StatusConflict, "tunnel_dispatch_conflict"
	}
	log.Printf("tunnel dispatch rejected code=%s status=%d", code, status)
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(map[string]any{"error": map[string]any{"code": code, "message": "The selected machine could not accept this tunnel request.", "retryable": retryable}})
}
