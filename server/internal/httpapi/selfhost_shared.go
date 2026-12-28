package httpapi

import (
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
)

// registerShared adds the routes that let one more account have a node: making, looking at and using a code. All of them are for a browser
// session, as the rest of a workspace's servers.
func (h *SelfhostHandlers) registerShared(mux *http.ServeMux, write func(http.Handler) http.Handler) {
	type code struct {
		Code string `json:"code"`
	}
	mux.Handle("POST /v1/selfhost/servers/{serverID}/share-code", write(h.serverRoute(201, func(_ http.ResponseWriter, r *http.Request, actor string, scope selfhost.Scope) (any, error) {
		return h.Service.CreateShareCode(r.Context(), actor, scope, r.PathValue("serverID"))
	})))
	mux.Handle("POST /v1/selfhost/share-codes/inspect", write(h.serverRoute(200, func(w http.ResponseWriter, r *http.Request, actor string, scope selfhost.Scope) (any, error) {
		var in code
		if err := selfhostBody(w, r, &in); err != nil {
			return nil, err
		}
		return struct{}{}, h.Service.InspectShareCode(r.Context(), actor, scope, in.Code)
	})))
	mux.Handle("POST /v1/selfhost/shared-servers", write(h.serverRoute(201, func(w http.ResponseWriter, r *http.Request, actor string, scope selfhost.Scope) (any, error) {
		var in struct {
			code
			Region string `json:"region"`
			NodeID string `json:"node_id"`
			Name   string `json:"name"`
		}
		if err := selfhostBody(w, r, &in); err != nil {
			return nil, err
		}
		v, err := h.Service.AddSharedServer(r.Context(), actor, scope, in.Code, in.Region, in.NodeID, in.Name)
		return h.markServer(r, v), err
	})))
}

func selfhostBody(w http.ResponseWriter, r *http.Request, into any) error {
	body, err := selfhostRead(w, r)
	if err == nil {
		err = selfhostDecodeStrict(body, into)
	}
	return err
}
