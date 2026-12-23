package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
)

type statusNodeLister interface {
	ListStatusNodes(context.Context) ([]controlplane.StatusNode, error)
	ListStatusMachines(context.Context) ([]controlplane.StatusMachine, error)
}

type statusCounter interface {
	StatusCounts(context.Context) (map[string]int64, error)
}

// registerStatusNodesRoute serves the status page's component inventory, and the machines and stuck work the operators'
// problems page watches, to the status Worker only: one request a minute however many nodes there are, with a dedicated
// bearer credential (PAPERBOAT_STATUS_NODES_TOKEN); without one the route does not exist.
func registerStatusNodesRoute(mux *http.ServeMux, token string, nodes statusNodeLister, counter statusCounter) {
	if token == "" {
		return
	}
	mux.HandleFunc("GET /v1/operations/status/nodes", serviceTokenGuard(token, "status_nodes_unauthorized", "A dedicated status inventory credential is required.", func(w http.ResponseWriter, r *http.Request) {
		list, err := nodes.ListStatusNodes(r.Context())
		machines, machinesErr := nodes.ListStatusMachines(r.Context())
		counts, countsErr := counter.StatusCounts(r.Context())
		if err := errors.Join(err, machinesErr, countsErr); err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "status_nodes_unavailable", "The node inventory is unavailable. Retry later.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"nodes": list, "machines": machines, "counts": counts}})
	}))
}
