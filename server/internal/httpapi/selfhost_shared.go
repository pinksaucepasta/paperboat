package httpapi

import (
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
)

// registerShared adds the routes of a node that several accounts use: its owner's under servers/, the others' under shared-servers/.
// All of them are for a browser session, as the rest of a workspace's servers.
func (h *SelfhostHandlers) registerShared(mux *http.ServeMux, read, write func(http.Handler) http.Handler) {
	type code struct {
		Code string `json:"code"`
	}
	mux.Handle("POST /v1/selfhost/servers/{serverID}/share-code", write(h.serverRoute(201, func(_ http.ResponseWriter, r *http.Request, actor string, _ selfhost.Scope) (any, error) {
		return h.Service.CreateShareCode(r.Context(), actor, r.PathValue("serverID"))
	})))
	mux.Handle("GET /v1/selfhost/servers/{serverID}/accounts", read(h.serverRoute(200, func(_ http.ResponseWriter, r *http.Request, actor string, _ selfhost.Scope) (any, error) {
		return h.Service.ListServerAccounts(r.Context(), actor, r.PathValue("serverID"))
	})))
	mux.Handle("DELETE /v1/selfhost/servers/{serverID}/accounts/{account_ref}", write(h.serverRoute(204, func(_ http.ResponseWriter, r *http.Request, actor string, _ selfhost.Scope) (any, error) {
		return nil, h.Service.EndServerAccount(r.Context(), actor, r.PathValue("serverID"), r.PathValue("account_ref"))
	})))
	mux.Handle("POST /v1/selfhost/share-codes/inspect", write(h.serverRoute(200, func(w http.ResponseWriter, r *http.Request, actor string, scope selfhost.Scope) (any, error) {
		var in code
		if err := selfhostBody(w, r, &in); err != nil {
			return nil, err
		}
		return h.Service.InspectShareCode(r.Context(), actor, scope, in.Code)
	})))
	mux.Handle("GET /v1/selfhost/shared-servers", read(h.serverRoute(200, func(_ http.ResponseWriter, r *http.Request, actor string, scope selfhost.Scope) (any, error) {
		return h.Service.ListSharedServers(r.Context(), actor, scope)
	})))
	mux.Handle("POST /v1/selfhost/shared-servers", write(h.serverRoute(201, func(w http.ResponseWriter, r *http.Request, actor string, scope selfhost.Scope) (any, error) {
		var in code
		if err := selfhostBody(w, r, &in); err != nil {
			return nil, err
		}
		return h.Service.AddSharedServer(r.Context(), actor, scope, in.Code)
	})))
	mux.Handle("PATCH /v1/selfhost/shared-servers/{serverID}", write(h.serverRoute(200, func(w http.ResponseWriter, r *http.Request, actor string, scope selfhost.Scope) (any, error) {
		var change selfhost.SharedServerChange
		if err := selfhostBody(w, r, &change); err != nil {
			return nil, err
		}
		return h.Service.ChangeSharedServer(r.Context(), actor, scope, r.PathValue("serverID"), change)
	})))
	mux.Handle("DELETE /v1/selfhost/shared-servers/{serverID}", write(h.serverRoute(204, func(_ http.ResponseWriter, r *http.Request, actor string, scope selfhost.Scope) (any, error) {
		return nil, h.Service.LeaveSharedServer(r.Context(), actor, scope, r.PathValue("serverID"))
	})))
}

func selfhostBody(w http.ResponseWriter, r *http.Request, into any) error {
	body, err := selfhostRead(w, r)
	if err == nil {
		err = selfhostDecodeStrict(body, into)
	}
	return err
}
