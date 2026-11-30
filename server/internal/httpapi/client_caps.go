package httpapi

import (
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
)

// clientCaps sends the client-enforced product caps (server/internal/limits.Client): host runtime,
// recipe, tunnel route and list paging. Public: the values are the same for every caller.
func clientCaps(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=300")
	writeJSON(w, http.StatusOK, SuccessResponse{Data: limits.Client()})
}
