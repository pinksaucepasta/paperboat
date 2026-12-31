package httpapi

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strconv"

	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

// TunnelLeaseAPI is what only a temporary tunnel has: a lease, renewed and ended by its owner. Everything else about it is
// a tunnel's (tunnelv1.API).
type TunnelLeaseAPI interface {
	Create(context.Context, tunnelapi.RequestContext, tunnellease.CreateRequest) (tunnellease.CreateResult, error)
	// Temporary reports whether only a lease keeps this tunnel; false for one that does not exist.
	Temporary(ctx context.Context, tunnelID string) (bool, error)
	Renew(ctx context.Context, request tunnelapi.RequestContext, tunnelID, ownerSessionID string) (tunnellease.LeaseResult, error)
	Stop(context.Context, tunnelapi.RequestContext, string, tunnellease.MutationRequest) (tunnellease.StopResult, error)
}

func tunnelLeaseCreate(service TunnelLeaseAPI, identities machineRequestVerifier) http.HandlerFunc {
	type request struct {
		tunnelCreateDocument
		Domains []string `json:"domains,omitempty"`
		Lease   struct {
			OwnerMachineID   string `json:"owner_machine_id"`
			OwnerSessionID   string `json:"owner_session_id"`
			OwnerSessionKind string `json:"owner_session_kind"`
		} `json:"lease"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		raw, ok := readTunnelRequestBody(w, r)
		if !ok {
			return
		}
		hash, err := tunnelapi.RequestHash(raw)
		if err != nil {
			writeTunnelError(w, r, fmt.Errorf("%w: %v", tunnellease.ErrInvalidInput, err))
			return
		}
		key, err := tunnelapi.ParseIdempotencyKey(r.Header)
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		var body request
		if !decodeTunnelJSON(raw, &body) || !validPublisherWorkspaceField(raw, body.Workspace) {
			writeTunnelError(w, r, fmt.Errorf("%w: invalid tunnel create document", tunnellease.ErrInvalidInput))
			return
		}
		if body.Lease.OwnerSessionKind != "local_lease" && body.Lease.OwnerSessionKind != "foreground" {
			writeTunnelError(w, r, fmt.Errorf("%w: owner_session_kind must be local_lease or foreground", tunnellease.ErrInvalidInput))
			return
		}
		if body.Name != "" || body.Subdomain != "" || body.Region != "" || body.UDPOrigin != nil || body.Origin.PreserveHost != nil {
			writeTunnelError(w, r, fmt.Errorf("%w: a temporary tunnel serves one web address that Paperboat picks: it takes no name, subdomain, region, udp_origin or preserve_host", tunnellease.ErrInvalidInput))
			return
		}
		serviceID := ""
		if body.Service != nil {
			if body.Service.ID == "" || body.Service.Port < 1 || body.Service.Port > 65535 || body.Origin.Address != "" {
				writeTunnelError(w, r, fmt.Errorf("%w: a tunnel of a service takes an id and a port, and no address", tunnellease.ErrInvalidInput))
				return
			}
			serviceID, body.Origin.Address = body.Service.ID, "localhost:"+strconv.Itoa(body.Service.Port) // its address is known when it is stored
			if body.AccessMode == "" {
				body.AccessMode = "private"
			}
		}
		target := tunnellease.Target{Scheme: body.Origin.Scheme, Address: body.Origin.Address}
		if body.Origin.HostOverride != nil {
			target.HostHeader = *body.Origin.HostOverride
		}
		// A file tunnel is made only by sharing an Inbox file, which checks the file and its size.
		if target.Scheme == "file" {
			writeTunnelError(w, r, fmt.Errorf("%w: share an Inbox file or folder with POST /v1/machines/{id}/inbox/share", tunnellease.ErrInvalidInput))
			return
		}
		requestContext, ok := tunnelMutationRequest(w, r, raw, key, identities)
		if !ok {
			return
		}
		bound, _, _, bindErr := BindWorkspaceSelector(r, body.Workspace, body.Workspace != nil || r.URL.Query().Has("workspace"))
		if bindErr != nil {
			writeTunnelError(w, r, fmt.Errorf("%w: %v", tunnellease.ErrInvalidInput, bindErr))
			return
		}
		if r, ok = inHostTeam(w, bound, requestContext.Actor); !ok {
			return
		}
		r = withSSONamed(r, requestContext.Actor.Authority(), usermachines.SSOSubject{Machine: body.Lease.OwnerMachineID})
		result, err := service.Create(r.Context(), requestContext, tunnellease.CreateRequest{
			OwnerMachineID: body.Lease.OwnerMachineID, OwnerSessionID: body.Lease.OwnerSessionID, OwnerSessionKind: body.Lease.OwnerSessionKind, Target: target, ServiceID: serviceID,
			AccessMode: body.AccessMode, ExpiresAt: body.ExpiresAt, Domains: body.Domains, IdempotencyKey: key, RequestHash: hash,
		})
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		writeLeaseCreateResult(w, result)
	}
}

// writeLeaseCreateResult answers a create with the temporary tunnel when it is ready, or its operation.
func writeLeaseCreateResult(w http.ResponseWriter, result tunnellease.CreateResult) {
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.Header().Set("ETag", result.ETag)
	// The operation ID is durable server metadata needed by a host to
	// resume its local carrier after an exact 200 replay. Keep it out of
	// the public tunnel resource and expose it on every create response.
	w.Header().Set("X-Paperboat-Operation-ID", result.Operation.ID)
	status := http.StatusAccepted
	var data any = result.Operation
	if result.Operation.State == "succeeded" {
		status = http.StatusOK
		data = result.Tunnel
	} else {
		w.Header().Set("Location", "/v1/operations/"+result.Operation.ID)
	}
	writeJSON(w, status, SuccessResponse{Data: data})
}

func tunnelLeaseStop(service TunnelLeaseAPI, identities machineRequestVerifier) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tunnelID := tunnelIDFromPath(r)
		generation, err := tunnelapi.ParseIfMatch(r.Header, "tunnel", tunnelID)
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		key, err := tunnelapi.ParseIdempotencyKey(r.Header)
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		raw, ok := readTunnelRequestBody(w, r)
		if !ok {
			return
		}
		if len(bytes.TrimSpace(raw)) > 0 && !isEmptyTunnelMutation(raw) {
			writeTunnelError(w, r, fmt.Errorf("%w: a tunnel is stopped without a document", tunnellease.ErrInvalidInput))
			return
		}
		requestContext, ok := tunnelMutationRequest(w, r, raw, key, identities)
		if !ok {
			return
		}
		result, err := service.Stop(r.Context(), requestContext, tunnelID, tunnellease.MutationRequest{
			ExpectedGeneration: generation, IdempotencyKey: key,
		})
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store, no-transform")
		w.Header().Set("ETag", result.ETag)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: result.Tunnel})
	}
}
