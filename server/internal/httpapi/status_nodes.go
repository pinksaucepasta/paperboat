package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/problems"
)

type statusNodeLister interface {
	ListStatusNodes(context.Context) ([]controlplane.StatusNode, error)
	ListStatusMachines(context.Context) ([]controlplane.StatusMachine, error)
}

// registerStatusNodesRoute serves the status page's component inventory, and the nodes the server has not heard from
// (the page asks each of those by name), to the status Worker only: one request a minute however many nodes there are,
// with a dedicated bearer credential (PAPERBOAT_STATUS_NODES_TOKEN); without one the route does not exist.
func registerStatusNodesRoute(mux *http.ServeMux, token string, nodes statusNodeLister) {
	if token == "" {
		return
	}
	mux.HandleFunc("GET /v1/operations/status/nodes", serviceTokenGuard(token, "status_nodes_unauthorized", "A dedicated status inventory credential is required.", func(w http.ResponseWriter, r *http.Request) {
		list, err := nodes.ListStatusNodes(r.Context())
		machines, machinesErr := nodes.ListStatusMachines(r.Context())
		if err := errors.Join(err, machinesErr); err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "status_nodes_unavailable", "The node inventory is unavailable. Retry later.", err)
			return
		}
		quiet := []string{}
		for _, m := range machines {
			if time.Duration(m.AgeSeconds)*time.Second > problems.SilentMachine {
				quiet = append(quiet, m.Nodes...)
			}
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"nodes": list, "quiet": quiet}})
	}))
}
