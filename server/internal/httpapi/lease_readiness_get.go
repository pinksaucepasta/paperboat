package httpapi

import (
	"context"
	"fmt"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
	"net/http"
	"strings"
)

type LeaseReadinessReadAPI interface {
	GetMachineReadiness(context.Context, tunnelapi.RequestContext, string) (tunnellease.LeaseResult, error)
}

func tunnelLeaseReadinessGet(service LeaseReadinessReadAPI, identities machineRequestVerifier) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSpace(r.Header.Get("X-Paperboat-Machine-Identity")) == "" || strings.TrimSpace(r.Header.Get("X-Paperboat-Machine-Proof")) == "" {
			writeTunnelAPIError(w, r, http.StatusUnauthorized, "machine_identity_required", "A signed host identity is required.", "unchanged", false, "run_on_authorized_host")
			return
		}
		if r.ContentLength != 0 {
			writeTunnelLeaseError(w, r, fmt.Errorf("%w: readiness GET requires an empty body", tunnellease.ErrInvalidInput))
			return
		}
		request, ok := tunnelLeaseRequestContext(w, r, nil, "", identities)
		if !ok {
			return
		}
		result, err := service.GetMachineReadiness(r.Context(), request, tunnelIDFromPath(r))
		if err != nil {
			writeTunnelLeaseError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store, no-transform")
		w.Header().Set("ETag", result.ETag)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: result.Tunnel})
	}
}
