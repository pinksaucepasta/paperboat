package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/shared/paging"
)

type hostedEdgeLister interface {
	ListHostedEdges(context.Context, string, string, int) (controlplane.HostedEdgePage, error)
}

type hostedRelayLister interface {
	ListHostedRelays(context.Context, string, string, int) (controlplane.HostedRelayPage, error)
}

func hostedEdgeList(service hostedEdgeLister) http.HandlerFunc {
	return inventoryPageHandler("edges", "Hosted edge inventory", "edge_inventory_unavailable", func(ctx context.Context, account, after string, limit int) (controlplane.HostedEdgePage, error) {
		return service.ListHostedEdges(ctx, account, after, limit)
	}, func(page *controlplane.HostedEdgePage) *string { return &page.NextCursor })
}

func hostedRelayList(service hostedRelayLister) http.HandlerFunc {
	return inventoryPageHandler("relays", "Relay inventory", "relay_inventory_unavailable", func(ctx context.Context, account, after string, limit int) (controlplane.HostedRelayPage, error) {
		return service.ListHostedRelays(ctx, account, after, limit)
	}, func(page *controlplane.HostedRelayPage) *string { return &page.NextCursor })
}

// inventoryPageHandler serves one cursor-paged node inventory (edges, relays) for the signed-in account. The service
// pages by region id; next is where its page names the last one, which goes out as the list's cursor.
func inventoryPageHandler[P any](name, what, unavailable string, list func(context.Context, string, string, int) (P, error), next func(*P) *string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := principalFromContext(r.Context())
		if !ok || principal.User.ID == "" {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		cursors := paging.List{Name: name, Owner: principal.User.ID}
		limit, limitErr := paging.Limit(r.URL.Query())
		after, cursorErr := cursors.Key(r.URL.Query().Get("cursor"))
		if limitErr != nil || cursorErr != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Use a valid cursor and limit.")
			return
		}
		page, err := list(r.Context(), principal.User.ID, after, limit)
		if err != nil {
			if errors.Is(err, controlplane.ErrInvalidEdgePage) {
				writeError(w, r, http.StatusBadRequest, "invalid_request", "Use a valid cursor and limit.")
			} else {
				writeError(w, r, http.StatusServiceUnavailable, unavailable, what+" is unavailable. Retry later.", err)
			}
			return
		}
		if last := next(&page); *last != "" {
			*last = cursors.Cursor(*last)
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: page})
	}
}
