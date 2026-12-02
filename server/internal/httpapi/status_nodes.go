package httpapi

import (
	"context"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
)

type statusNodeLister interface {
	ListStatusNodes(context.Context) ([]controlplane.StatusNode, error)
}

// registerStatusNodesRoute serves the status page's component inventory to the status Worker only: a dedicated bearer
// credential (PAPERBOAT_STATUS_NODES_TOKEN); without one the route does not exist.
func registerStatusNodesRoute(mux *http.ServeMux, token string, nodes statusNodeLister) {
	if token == "" || nodes == nil {
		return
	}
	mux.HandleFunc("GET /v1/operations/status/nodes", serviceTokenGuard(token, "status_nodes_unauthorized", "A dedicated status inventory credential is required.", func(w http.ResponseWriter, r *http.Request) {
		list, err := nodes.ListStatusNodes(r.Context())
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "status_nodes_unavailable", "The node inventory is unavailable. Retry later.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"nodes": list}})
	}))
}
