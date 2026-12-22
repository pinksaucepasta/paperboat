package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunneldispatch"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// MachineTunnelCreator has a machine create a tunnel with its own proof (*tunneldispatch.Dispatcher).
type MachineTunnelCreator interface {
	Create(context.Context, tunneldispatch.Request) (string, error)
}

// workspaceCheck is ValidateWorkspaceSelection of the router's workspace service.
type workspaceCheck func(ctx context.Context, account string) (workspace.Scope, bool, error)

// machineTunnelCreate passes a console's tunnel on to one of the person's own machines and answers the tunnel that
// machine created. Nothing is created here: POST /v1/tunnels still takes only the machine's signed request.
func machineTunnelCreate(machines MachineTunnelCreator, tunnels tunnelv1.API, allowed workspaceCheck) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request, ok := tunnelRequestFromHTTP(w, r)
		if !ok {
			return
		}
		body, ok := readTunnelRequestBody(w, r)
		if !ok {
			return
		}
		var document tunnelCreateDocument
		if !decodeTunnelJSON(body, &document) || document.Workspace == nil {
			writeTunnelError(w, r, fmt.Errorf("%w: invalid tunnel create document", tunnelv1.ErrInvalidInput))
			return
		}
		if err := tunnelv1.ValidateCreateRequest(document.request()); err != nil {
			writeTunnelError(w, r, err)
			return
		}
		key, err := previewtunnelapi.ParseIdempotencyKey(r.Header)
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		r, _, _, err = BindWorkspaceSelector(r, document.Workspace, true)
		if err != nil {
			writeWorkspaceError(w, r, err)
			return
		}
		scope, _, err := allowed(r.Context(), request.Actor.AccountID)
		if err != nil {
			writeWorkspaceError(w, r, err)
			return
		}
		// Written anew: the machine reads the fields this server knows, and only those.
		if body, err = json.Marshal(document); err != nil {
			writeTunnelError(w, r, err)
			return
		}
		id, err := machines.Create(r.Context(), tunneldispatch.Request{
			ActorID: request.Actor.AccountID, MachineID: r.PathValue("machine_id"), TeamID: scope.TeamID,
			IdempotencyKey: key, RequestID: request.RequestID, CorrelationID: request.CorrelationID, Body: body,
		})
		if err != nil {
			writeMachineTunnelError(w, r, err)
			return
		}
		tunnel, err := tunnels.GetTunnel(r.Context(), request, id)
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		w.Header().Set("ETag", tunnel.ETag)
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusCreated, SuccessResponse{Data: tunnel})
	}
}

func writeMachineTunnelError(w http.ResponseWriter, r *http.Request, err error) {
	var refusal *tunneldispatch.Refusal
	switch {
	case errors.As(err, &refusal):
		writeErrorDetails(w, r, refusal.Status, refusal.Code, refusal.Message, refusal.Details)
	case errors.Is(err, tunneldispatch.ErrMachineOffline):
		writeError(w, r, http.StatusConflict, "machine_offline", "The machine is offline, or it is not one of your own machines that may create tunnels in this workspace.")
	case errors.Is(err, tunneldispatch.ErrMachineUnreachable):
		writeError(w, r, http.StatusServiceUnavailable, "machine_unreachable", "The machine did not create the tunnel. Check that Paperboat is up to date on it, then try again.", err)
	default:
		writeTunnelError(w, r, err)
	}
}
