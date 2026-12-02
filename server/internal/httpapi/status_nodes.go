package httpapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/nodeauth"
)

type statusNodeLister interface {
	ListStatusNodes(context.Context) ([]controlplane.StatusNode, error)
}

// registerStatusNodesRoute serves the status page's component inventory to the status Worker only: a dedicated bearer
// credential (PAPERBOAT_STATUS_NODES_TOKEN, the backup-report pattern); without one the route does not exist.
func registerStatusNodesRoute(mux *http.ServeMux, token string, nodes statusNodeLister) {
	if token == "" || nodes == nil {
		return
	}
	want := sha256.Sum256([]byte(token))
	mux.HandleFunc("GET /v1/operations/status/nodes", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		got := sha256.Sum256([]byte(nodeauth.Bearer(r)))
		if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			writeError(w, r, http.StatusUnauthorized, "status_nodes_unauthorized", "A dedicated status inventory credential is required.")
			return
		}
		list, err := nodes.ListStatusNodes(r.Context())
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "status_nodes_unavailable", "The node inventory is unavailable. Retry later.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"nodes": list}})
	})
}
