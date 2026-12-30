package httpapi

import (
	"fmt"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// GET /v1/tunnels: a workspace's tunnels, lasting and temporary, newest first with the paused ones after what runs. The
// ones that ended are listed, and counted, only when a state asks for them: a team keeps thousands.

func tunnelList(tunnels tunnelv1.API) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request, ok := tunnelRequestFromHTTP(w, r)
		if !ok {
			return
		}
		filters, valid := readCursorInventoryQuery(w, r, []string{"live", "paused", "ended", "active", "connecting", "ready", "expired", "stopped", "owner_disconnected", "deleted"}, "machine_id", "lifetime", "service_id")
		if !valid {
			return
		}
		machineID, valid := readIDFilter(w, r, "machine_id")
		if !valid {
			return
		}
		serviceID, valid := readIDFilter(w, r, "service_id")
		if !valid {
			return
		}
		lifetime := r.URL.Query().Get("lifetime")
		if lifetime != "" && lifetime != "temporary" && lifetime != "lasting" {
			writeError(w, r, http.StatusBadRequest, "invalid_inventory_query", "lifetime must be temporary or lasting.")
			return
		}
		limit, err := paging.Limit(r.URL.Query())
		if err != nil {
			writeTunnelError(w, r, fmt.Errorf("%w: %v", tunnelv1.ErrInvalidInput, err))
			return
		}
		state := filters.State
		if state == "" {
			state = tunnelv1.StateCurrent
		}
		ctx := workspace.WithInventoryFilters(personalWorkspaceContext(r.Context()), workspace.InventoryFilters{Q: filters.Q, State: state, Owner: filters.Owner, MachineID: machineID, Lifetime: lifetime, ServiceID: serviceID})
		page, err := tunnels.ListTunnels(ctx, request, r.URL.Query().Get("cursor"), limit)
		if err == nil && page.Counts == nil {
			page.Counts, err = tunnels.CountRunningTunnels(ctx, request)
		}
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, SuccessResponse{Data: page})
	}
}
