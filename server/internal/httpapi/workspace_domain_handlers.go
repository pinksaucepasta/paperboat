package httpapi

import (
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"io"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"
)

// Workspace domains (PLAN F8-02): GET/POST /v1/domains, GET/DELETE /v1/domains/{domain_id},
// POST /v1/domains/{domain_id}/check.
func workspaceDomainHandler(service *workspacedomain.Service, action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		ctx := personalWorkspaceContext(r.Context())
		account, id := p.User.ID, r.PathValue("domain_id")
		var (
			view workspacedomain.View
			err  error
		)
		switch action {
		case "list":
			limit, offset, ok := readOffsetPage(w, r)
			if !ok {
				return
			}
			var views []workspacedomain.View
			var total int
			if views, total, err = service.List(ctx, account, limit, offset); err == nil {
				writeJSON(w, http.StatusOK, SuccessResponse{Data: paging.ByOffset(views, limit, offset, total)})
				return
			}
		case "add":
			var body struct {
				Hostname string `json:"hostname"`
				Purpose  string `json:"purpose"`
			}
			decoder := json.NewDecoder(io.LimitReader(r.Body, 4096))
			if decoder.Decode(&body) != nil {
				writeError(w, r, http.StatusBadRequest, "invalid_request", `Send {"hostname": "dev.example.com"}.`)
				return
			}
			if body.Purpose == "" {
				body.Purpose = workspacedomain.PurposeTunnels
			}
			if view, err = service.Add(ctx, account, p.User.ID, body.Hostname, body.Purpose); err == nil {
				writeJSON(w, http.StatusCreated, SuccessResponse{Data: view})
				return
			}
		case "get":
			view, err = service.Get(ctx, account, id)
		case "check":
			view, err = service.Check(ctx, account, id)
		case "default":
			if id == serverPrivateDomain {
				id = ""
			}
			if err = service.SetDefault(ctx, p.User.ID, id); err == nil {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		case "remove":
			if err = service.Remove(ctx, account, id); err == nil {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		if err == nil {
			writeJSON(w, http.StatusOK, SuccessResponse{Data: view})
			return
		}
		writeWorkspaceDomainError(w, r, err)
	}
}

// serverPrivateDomain is the {domain_id} of the server's own private access domain, the default until another one is picked.
const serverPrivateDomain = "server"

// registerPrivateDomains are the private access domains the server's admin adds for every workspace, beside the server's own.
func registerPrivateDomains(mux *http.ServeMux, opts Options) {
	if opts.Domains == nil {
		return
	}
	service := opts.Domains.Installation()
	for route, action := range map[string]string{
		"GET /v1/admin/private-domains":                      "list",
		"POST /v1/admin/private-domains":                     "add",
		"DELETE /v1/admin/private-domains/{domain_id}":       "remove",
		"POST /v1/admin/private-domains/{domain_id}/check":   "check",
		"POST /v1/admin/private-domains/{domain_id}/default": "default",
	} {
		mux.Handle(route, operatorRoute(opts, workspaceDomainHandler(service, action)))
	}
}

func writeWorkspaceDomainError(w http.ResponseWriter, r *http.Request, err error) {
	var inUse *workspacedomain.InUseError
	var held *workspacedomain.PrivateExistsError
	switch {
	case errors.As(err, &held):
		writeError(w, r, http.StatusConflict, "private_domain_exists", "This workspace already uses "+held.Hostname+" for private access. Remove it first.")
	case errors.Is(err, workspacedomain.ErrOtherPurpose):
		writeError(w, r, http.StatusConflict, "domain_other_purpose", "This domain is already added for the other use. Remove it first, or add a subdomain of it.")
	case errors.Is(err, workspacedomain.ErrInvalidPurpose):
		writeError(w, r, http.StatusBadRequest, "invalid_domain_purpose", `Choose what the domain is for: "tunnels" or "private".`)
	case errors.As(err, &inUse):
		writeErrorDetails(w, r, http.StatusConflict, "domain_in_use", "Tunnels use names under this domain. Remove those hostnames, or delete those tunnels, first.", map[string]any{"used_by": inUse.Uses})
	case errors.Is(err, workspacedomain.ErrInvalidHostname):
		writeError(w, r, http.StatusBadRequest, "invalid_domain", "Enter a domain you control, such as example.com or dev.example.com (no wildcard, no https://).")
	case errors.Is(err, workspacedomain.ErrReserved):
		writeError(w, r, http.StatusBadRequest, "domain_reserved", "This server already uses that domain or one around it. Add another domain you control.")
	case errors.Is(err, workspacedomain.ErrConflict):
		writeError(w, r, http.StatusConflict, "domain_conflict", "A workspace has verified this domain or one around it. Remove it there first, or add another domain.")
	case errors.Is(err, workspacedomain.ErrForbidden):
		writeError(w, r, http.StatusForbidden, "domain_forbidden", "Only team owners and admins add or remove team domains.")
	case errors.Is(err, workspacedomain.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "domain_not_found", "Domain not found in this workspace.")
	case errors.Is(err, workspacedomain.ErrTooMany):
		writeError(w, r, http.StatusConflict, "too_many_private_domains", "A server can have 7 private access domains beside its own. Remove one first.")
	case errors.Is(err, workspacedomain.ErrUnavailable):
		writeError(w, r, http.StatusServiceUnavailable, "domains_unavailable", "Custom domains are not configured on this server.")
	case errors.Is(err, workspace.ErrSSORequired), errors.Is(err, workspace.ErrInvalid), errors.Is(err, workspace.ErrForbidden):
		writeWorkspaceError(w, r, err)
	default:
		writeError(w, r, http.StatusInternalServerError, "internal_error", "The domain request failed.", err)
	}
}

// privateNameCheck answers a computer's machine guard, which holds no credential (GET /v1/private-names/{name}).
func privateNameCheck(service *workspacedomain.Service, limiter *ratelimit.Limiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ok, wait := limiter.Allow("private-name:" + limitedAddress(r)); !ok {
			writeRateLimited(w, r, wait)
			return
		}
		here, err := service.CheckPrivateName(r.Context(), r.PathValue("name"))
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "private_name_unavailable", "The name could not be checked. Try again.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]bool{"points_to_computer": here}})
	}
}
