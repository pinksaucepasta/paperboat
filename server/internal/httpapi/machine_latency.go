package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/machinelatency"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

type machineLatencyService interface {
	List(context.Context, string) ([]machinelatency.Item, error)
}

type machineLookup interface {
	Get(context.Context, string, string) (usermachines.UserMachine, error)
}

// machineLatencyList shows what the machine measured to the edges and relays it can use.
func machineLatencyList(machines machineLookup, latency machineLatencyService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		machine, err := machines.Get(r.Context(), p.User.ID, r.PathValue("machine_id"))
		if errors.Is(err, usermachines.ErrNotFound) || err == nil && machine.Reach != nil {
			writeError(w, r, http.StatusNotFound, "user_machine_not_found", "Machine was not found.")
			return
		}
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
			return
		}
		items, err := latency.List(r.Context(), machine.ID)
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"items": items}})
	}
}
