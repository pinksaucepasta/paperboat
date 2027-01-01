package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
)

const (
	// TunnelCreateCapability admits the control plane's request to create one tunnel.
	TunnelCreateCapability = "tunnel.create.v1"
	maxTunnelCreateBytes   = 16 << 10
	// tunnelCreateTimeout ends before the control plane stops waiting for this machine.
	tunnelCreateTimeout = 12 * time.Second
)

// TunnelCreator creates a tunnel with this machine's own signed request, as `pb tunnel create` here does. askedBy is the
// credential the control plane asked with: on a machine a team owns the tunnel is then made for that person.
type TunnelCreator func(ctx context.Context, input api.TunnelCreateInput, idempotencyKey, askedBy string) (api.TunnelMutation, error)

type TunnelCreateHandlerConfig struct {
	Authorizer AuthorizerFactory
	MachineID  string
	Create     TunnelCreator
}

// NewTunnelCreateHandler serves POST /v1/tunnel-creates: a person who may create tunnels on this machine asked for one in the web
// console, and the control plane passes the request on with a single-use credential bound to this machine, that person
// and the exact body. The control plane checks the create again, against this machine's proof.
func NewTunnelCreateHandler(config TunnelCreateHandlerConfig) (http.Handler, error) {
	config.MachineID = strings.TrimSpace(config.MachineID)
	if config.Authorizer == nil || config.MachineID == "" || config.Create == nil {
		return nil, errors.New("invalid tunnel create handler configuration")
	}
	return personRequest{config.Authorizer, config.MachineID, TunnelCreateCapability, "tunnel_create", maxTunnelCreateBytes}.handler(func(writer http.ResponseWriter, request *http.Request, body []byte, claims auth.Claims) {
		var input api.TunnelCreateInput
		if decodeStrict(body, &input) != nil {
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(request.Context(), tunnelCreateTimeout)
		defer cancel()
		askedBy, _ := bearerToken(request.Header.Values("Authorization")) // checked by personRequest
		created, err := config.Create(ctx, input, claims.IdempotencyKey, askedBy)
		answerTunnelCreate(request.Context(), writer, created, err)
	}), nil
}

func answerTunnelCreate(ctx context.Context, writer http.ResponseWriter, created api.TunnelMutation, err error) {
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
		errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", "tunnel", "tunnel_create", "service_failed", err)
		status, answer = http.StatusBadGateway, map[string]any{"error": map[string]any{"code": "tunnel_create_failed", "message": "The machine could not create the tunnel."}}
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(answer)
}
