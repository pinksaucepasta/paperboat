package httpapi

import (
	"errors"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/accessrules"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
)

// ipRules serves GET and PUT of one tunnel's owner IP lists (edge abuse plan 3.5).
func ipRules(store *accessrules.Store, write bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request, ok := tunnelRequestFromHTTP(w, r)
		if !ok {
			return
		}
		action := "read"
		if write {
			action = "write"
		}
		if err := tunnelapi.Authorize(request.Actor, tunnelapi.AccessRequest{AccountID: request.Actor.AccountID, Resource: "tunnels", Action: action}); err != nil {
			writeTunnelAPIError(w, r, http.StatusForbidden, "forbidden", "This credential cannot "+action+" tunnels.", "unchanged", false, "use_authorized_credential")
			return
		}
		var rules accessrules.Rules
		var err error
		if write {
			if !decodeStrictJSON(w, r, &rules) {
				return
			}
			rules, err = store.Put(r.Context(), request.Actor.ActorID, "tunnel", r.PathValue("tunnel_id"), rules)
		} else {
			rules, err = store.Get(r.Context(), request.Actor.ActorID, "tunnel", r.PathValue("tunnel_id"))
		}
		switch {
		case errors.Is(err, accessrules.ErrInvalid):
			writeTunnelAPIError(w, r, http.StatusBadRequest, "invalid_ip_rules", err.Error(), "unchanged", false, "fix_request")
		case errors.Is(err, accessrules.ErrEnded):
			writeTunnelAPIError(w, r, http.StatusConflict, "tunnel_ended", "This tunnel has ended. Create a new one instead.", "unchanged", false, "create_new_tunnel")
		case errors.Is(err, accessrules.ErrNotFound):
			writeTunnelAPIError(w, r, http.StatusNotFound, "tunnel_not_found", "The tunnel was not found, or this account cannot manage it.", "unchanged", false, "refresh")
		case err != nil:
			writeTunnelAPIError(w, r, http.StatusServiceUnavailable, "ip_rules_unavailable", "IP rules are unavailable. Try again.", "unknown", true, "retry", err)
		default:
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, SuccessResponse{Data: struct {
				accessrules.Rules
				Notes []string `json:"notes"`
			}{rules, rules.Notes()}})
		}
	}
}
