package httpapi

import (
	"net/http"
	"slices"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

func workspacesList(service *workspace.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		items, err := service.List(r.Context(), p.User.ID)
		if err != nil {
			writeWorkspaceError(w, r, err)
			return
		}
		if auth.ScopedToken(r.Context()).Valid || teamPin(r.Context()) != "" { // a scoped token, or a team's, does not see its creator's other workspaces
			only, _ := workspace.Pinned(r.Context())
			items = slices.DeleteFunc(items, func(i workspace.Item) bool { return i.ID != only.ID })
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"items": items}})
	}
}
