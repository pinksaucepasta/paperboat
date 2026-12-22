package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

const (
	// TunnelCreateCapability admits the control plane's request to create one tunnel.
	TunnelCreateCapability = "tunnel.create.v1"
	maxTunnelCreateBytes   = 16 << 10
	// tunnelCreateTimeout ends before the control plane stops waiting for this machine.
	tunnelCreateTimeout = 12 * time.Second
)

// TunnelCreator creates a tunnel with this machine's own signed request, as `pb tunnel create` here does.
type TunnelCreator func(ctx context.Context, input api.TunnelCreateInput, idempotencyKey string) (api.TunnelMutation, error)

type TunnelCreateHandlerConfig struct {
	Authorizer AuthorizerFactory
	MachineID  string
	Create     TunnelCreator
}

// NewTunnelCreateHandler serves POST /v1/tunnel-creates: the person this machine belongs to asked for a tunnel in the web
// console, and the control plane passes the request on with a single-use credential bound to this machine, that person
// and the exact body. The control plane checks the create again, against this machine's proof.
func NewTunnelCreateHandler(config TunnelCreateHandlerConfig) (http.Handler, error) {
	config.MachineID = strings.TrimSpace(config.MachineID)
	if config.Authorizer == nil || config.MachineID == "" || config.Create == nil {
		return nil, errors.New("invalid tunnel create handler configuration")
	}
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		reject := func(status int, stage string) {
			log.Printf("tunnel create request rejected stage=%s status=%d", stage, status)
			writer.WriteHeader(status)
		}
		if request.Method != http.MethodPost {
			reject(http.StatusMethodNotAllowed, "method")
			return
		}
		body, err := io.ReadAll(io.LimitReader(request.Body, maxTunnelCreateBytes+1))
		if err != nil || len(body) > maxTunnelCreateBytes {
			reject(http.StatusRequestEntityTooLarge, "body_limit")
			return
		}
		token, ok := bearerToken(request.Header.Values("Authorization"))
		if !ok {
			reject(http.StatusUnauthorized, "bearer")
			return
		}
		authorizer, err := config.Authorizer(token)
		if err != nil {
			reject(http.StatusUnauthorized, "authorizer")
			return
		}
		if closer, ok := authorizer.(interface{ CloseAuthorization() }); ok {
			defer closer.CloseAuthorization()
		}
		operation := request.Header.Get("X-Paperboat-Operation-Id")
		authorized, err := authorizer.Authorize(request.Context(), protocol.Frame{Type: "request", Version: protocol.ProtocolVersion, OperationID: operation, Capability: TunnelCreateCapability})
		if err != nil || authorized.MachineID != config.MachineID {
			reject(http.StatusForbidden, "authorization")
			return
		}
		claims, ok := authorized.Value.(auth.Claims)
		digest := sha256.Sum256(body)
		if !ok || claims.CredentialClass != "tunnel_create" || claims.MachineID != config.MachineID || operation == "" || claims.OperationID != operation ||
			claims.AccountID == "" || claims.UserID != claims.AccountID || claims.ActorID != claims.AccountID || claims.Subject != claims.AccountID ||
			claims.IdempotencyKey == "" || claims.IdempotencyKey != request.Header.Get("Idempotency-Key") || claims.RequestHash != hex.EncodeToString(digest[:]) || claims.ExpiresAt <= 0 {
			reject(http.StatusForbidden, "claim_binding")
			return
		}
		var input api.TunnelCreateInput
		if decodeStrict(body, &input) != nil {
			reject(http.StatusBadRequest, "body_decode")
			return
		}
		ctx, cancel := context.WithTimeout(request.Context(), tunnelCreateTimeout)
		defer cancel()
		created, err := config.Create(ctx, input, claims.IdempotencyKey)
		answerTunnelCreate(writer, created, err)
	}), nil
}

func answerTunnelCreate(writer http.ResponseWriter, created api.TunnelMutation, err error) {
	id := created.Tunnel.ID
	if id == "" {
		id = created.Operation.ResourceID
	}
	status, answer := http.StatusOK, any(map[string]string{"tunnel_id": id})
	var refusal *api.APIError
	switch {
	// Still being created: this machine may not read the tunnel, the control plane reads it for the person.
	case id != "" && (err == nil || errors.Is(err, api.ErrMachineAuthReadRequiresClientSession)):
	case errors.As(err, &refusal) && refusal.Status >= 400 && refusal.Status < 500 && refusal.Status != http.StatusUnauthorized:
		message := refusal.ServerMessage
		if message == "" {
			message = refusal.Message
		}
		status, answer = http.StatusUnprocessableEntity, map[string]any{"error": map[string]any{"status": refusal.Status, "code": refusal.Code, "message": message, "details": refusal.Details}}
	default:
		log.Printf("tunnel create failed: %v", err)
		status, answer = http.StatusBadGateway, map[string]any{"error": map[string]any{"code": "tunnel_create_failed", "message": "The machine could not create the tunnel."}}
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(answer)
}
