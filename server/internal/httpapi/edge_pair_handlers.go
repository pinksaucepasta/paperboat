package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// edgePairService is what the edge pair routes need of the self-host service.
type edgePairService interface {
	EdgePair(ctx context.Context, actor string, scope selfhost.Scope) (selfhost.EdgePair, error)
	OwnTunnelRegions(ctx context.Context, actor string, scope selfhost.Scope, base string) (selfhost.TunnelRegions, error)
	SetEdgePair(ctx context.Context, actor string, scope selfhost.Scope, kind, primaryRegion, fallbackRegion string) (selfhost.EdgePairChange, error)
	PreviewEdgePair(ctx context.Context, actor string, scope selfhost.Scope, kind, primaryRegion, fallbackRegion string) (selfhost.TunnelChanges, error)
}

// edgePairScope is the workspace of ?workspace= (Personal when absent), as the self-host service names it.
func edgePairScope(r *http.Request, actor string) selfhost.Scope {
	if scope, present, _ := requestWorkspace(r); present && scope.TeamID != "" {
		return selfhost.Scope{Kind: "team", ID: scope.TeamID}
	}
	return selfhost.Scope{Kind: "account", ID: actor}
}

func edgePairGet(service edgePairService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := principalFromContext(r.Context())
		if !ok || principal.User.ID == "" {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		pair, err := service.EdgePair(r.Context(), principal.User.ID, edgePairScope(r, principal.User.ID))
		if err != nil {
			writeEdgePairError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, SuccessResponse{Data: pair})
	}
}

// ownTunnelRegionsGet lists the regions of the workspace's own edges a TCP or UDP tunnel can name in its create request, and the host one gets
// without a choice.
func ownTunnelRegionsGet(service edgePairService, base string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := principalFromContext(r.Context())
		if !ok || principal.User.ID == "" {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		regions, err := service.OwnTunnelRegions(r.Context(), principal.User.ID, edgePairScope(r, principal.User.ID), base)
		if err != nil {
			writeEdgePairError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, SuccessResponse{Data: regions})
	}
}

// edgePairPut changes the pair; edgePairPreview answers what that would do to the workspace's tunnels and changes nothing.
func edgePairPut(service edgePairService) http.HandlerFunc {
	return edgePairWrite(func(ctx context.Context, actor string, scope selfhost.Scope, kind, primary, fallback string) (any, error) {
		return service.SetEdgePair(ctx, actor, scope, kind, primary, fallback)
	})
}

func edgePairPreview(service edgePairService) http.HandlerFunc {
	return edgePairWrite(func(ctx context.Context, actor string, scope selfhost.Scope, kind, primary, fallback string) (any, error) {
		return service.PreviewEdgePair(ctx, actor, scope, kind, primary, fallback)
	})
}

func edgePairWrite(change func(ctx context.Context, actor string, scope selfhost.Scope, kind, primary, fallback string) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := principalFromContext(r.Context())
		if !ok || principal.User.ID == "" {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		var body struct {
			Kind           string `json:"kind"`
			PrimaryRegion  string `json:"primary_region"`
			FallbackRegion string `json:"fallback_region"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		if !decodeStrictJSON(w, r, &body) {
			return
		}
		answer, err := change(r.Context(), principal.User.ID, edgePairScope(r, principal.User.ID), body.Kind, body.PrimaryRegion, body.FallbackRegion)
		if err != nil {
			writeEdgePairError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, SuccessResponse{Data: answer})
	}
}

func writeEdgePairError(w http.ResponseWriter, r *http.Request, err error) {
	var live *selfhost.LivePublicationsError
	var invalid *selfhost.InvalidPairError
	var domain *selfhost.DomainRequiredError
	switch {
	case errors.As(err, &domain):
		writeError(w, r, http.StatusConflict, "tunnel_domain_required", domain.Message)
	case errors.As(err, &live):
		writeLiveEdgeChange(w, r, live)
	case expectedHTTPErrorOnly(err, selfhost.ErrUnauthorized):
		writeError(w, r, http.StatusForbidden, "forbidden", "Only the owner or an admin of this workspace can change its edge pair.")
	case expectedHTTPErrorOnly(err, teams.ErrSuspended):
		writeError(w, r, http.StatusConflict, "team_suspended", teamSuspendedMessage)
	case errors.As(err, &invalid):
		writeError(w, r, http.StatusBadRequest, "invalid_request", invalid.Message)
	case expectedHTTPErrorOnly(err, selfhost.ErrInvalid):
		writeError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
	case expectedHTTPErrorOnly(err, selfhost.ErrEdgePairUnassigned):
		writeError(w, r, http.StatusNotFound, "edge_pair_unassigned", "No region can serve this workspace yet. Try again in a minute.")
	default:
		writeError(w, r, http.StatusServiceUnavailable, "edge_pair_unavailable", "The edge pair is unavailable. Retry later.", err)
	}
}

// writeLiveEdgeChange answers a refused edge ownership change: 409 with how many tunnels are running
// and the first few by name, so the console can list them and offer to stop them.
func writeLiveEdgeChange(w http.ResponseWriter, r *http.Request, live *selfhost.LivePublicationsError) {
	items := live.Items
	if items == nil {
		items = []selfhost.LiveItem{}
	}
	writeErrorDetails(w, r, http.StatusConflict, "tunnels_running", "Stop this workspace's running tunnels before switching between Paperboat's edges and your own servers.", map[string]any{"count": live.Count, "items": items})
}
