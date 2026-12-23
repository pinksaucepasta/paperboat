package httpapi

import (
	"fmt"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/browseraccess"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
)

// registerAccessKeyRoutes serves the access keys of a web tunnel or preview (browseraccess.AccessKey).
func registerAccessKeyRoutes(mux *http.ServeMux, opts Options) {
	access := opts.BrowserAccess.Access
	// Each route is written out with its method: the tests that hold API tokens to their workspace read the source.
	for kind, route := range map[string]struct{ list, create, remove string }{
		"tunnel": {
			"GET /v1/tunnels/{tunnel_id}/access-keys",
			"POST /v1/tunnels/{tunnel_id}/access-keys",
			"DELETE /v1/tunnels/{tunnel_id}/access-keys/{key_id}",
		},
		"preview": {
			"GET /v1/previews/{preview_id}/access-keys",
			"POST /v1/previews/{preview_id}/access-keys",
			"DELETE /v1/previews/{preview_id}/access-keys/{key_id}",
		},
	} {
		handle := func(route, access string, handler func(w http.ResponseWriter, r *http.Request, p principal, id string)) {
			var next http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				noStore(w)
				p, ok := principalFromContext(r.Context())
				if !ok || p.User.ID == "" {
					writeError(w, r, http.StatusUnauthorized, "authentication_required", "Sign in again.")
					return
				}
				handler(w, r, p, r.PathValue(kind+"_id"))
			})
			if access == "write" {
				next = requireCSRF(opts.Auth, next)
			}
			mux.Handle(route, requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope(kind+"s:"+access, next)))
		}
		handle(route.list, "read", func(w http.ResponseWriter, r *http.Request, p principal, id string) {
			keys, err := access.ListAccessKeys(r.Context(), p.User.ID, kind, id)
			if err != nil {
				accessKeyError(w, r, err)
				return
			}
			writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"items": keys}})
		})
		handle(route.create, "write", func(w http.ResponseWriter, r *http.Request, p principal, id string) {
			// A key lasts until someone deletes it, so only a person makes one: in the console, or with pb signed in as them.
			if p.MCP || p.APIToken != nil || p.Client != nil && (p.Client.APITokenID != "" || p.Client.RecipeID != "") {
				writeError(w, r, http.StatusForbidden, "access_key_needs_person", "Only a signed-in person can create an access key. Create it on the tunnel's page in the console, or with pb.")
				return
			}
			var in struct {
				Name string `json:"name"`
			}
			if !decodeStrictJSON(w, r, &in) {
				return
			}
			key, err := access.CreateAccessKey(r.Context(), p.User.ID, kind, id, in.Name)
			if err != nil {
				accessKeyError(w, r, err)
				return
			}
			writeJSON(w, http.StatusCreated, SuccessResponse{Data: key})
		})
		handle(route.remove, "write", func(w http.ResponseWriter, r *http.Request, p principal, id string) {
			if err := access.DeleteAccessKey(r.Context(), p.User.ID, kind, id, r.PathValue("key_id")); err != nil {
				accessKeyError(w, r, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
	}
}

func accessKeyError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case expectedHTTPErrorOnly(err, browseraccess.ErrInvalid):
		writeError(w, r, http.StatusBadRequest, "invalid_access_key_name", "Give the key a name of 1 to 64 characters.")
	case expectedHTTPErrorOnly(err, browseraccess.ErrAccessKeyName):
		writeError(w, r, http.StatusConflict, "access_key_name_taken", "This tunnel already has an access key with that name. Choose another name.")
	case expectedHTTPErrorOnly(err, browseraccess.ErrAccessKeyLimit):
		writeError(w, r, http.StatusConflict, "access_key_limit", fmt.Sprintf("A tunnel has at most %d access keys. Delete one you no longer use.", limits.Teams().AccessKeysPerTunnel))
	case expectedHTTPErrorOnly(err, browseraccess.ErrNotAuthorized):
		writeError(w, r, http.StatusNotFound, "not_found", "There is no such web tunnel or access key, or this account cannot manage it.")
	default:
		writeError(w, r, http.StatusServiceUnavailable, "access_keys_unavailable", "Access keys are unavailable right now. Try again.", err)
	}
}
