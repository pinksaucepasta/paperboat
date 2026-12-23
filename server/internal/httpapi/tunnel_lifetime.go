package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
)

// A tunnel is temporary while only its lease keeps it, and lasting otherwise. Both have the same routes here; the two
// services behind them differ (previewv1 and tunnelv1).

// tunnelCreateByLifetime creates a temporary tunnel when the document has a lease, and a lasting one otherwise.
func tunnelCreateByLifetime(temporary, lasting http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, maxTunnelRequest+1))
		var document struct {
			Lease json.RawMessage `json:"lease"`
		}
		r.Body = io.NopCloser(bytes.NewReader(body)) // the handlers check and hash the exact bytes, and refuse broken ones
		if err == nil && json.Unmarshal(body, &document) == nil && len(document.Lease) > 0 {
			temporary.ServeHTTP(w, r)
			return
		}
		lasting.ServeHTTP(w, r)
	}
}

// tunnelByLifetime serves a request on one tunnel by what the tunnel is now.
func tunnelByLifetime(leases PreviewLeaseAPI, temporary, lasting http.Handler) http.Handler {
	if leases == nil {
		return lasting
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		is, err := leases.Temporary(r.Context(), tunnelIDFromPath(r))
		switch {
		case err != nil:
			writePreviewLeaseError(w, r, err)
		case is:
			temporary.ServeHTTP(w, r)
		default:
			lasting.ServeHTTP(w, r)
		}
	})
}

// tunnelListByLifetime lists the temporary or the lasting tunnels, each with its own states, or both together.
func tunnelListByLifetime(tunnels tunnelv1.API, leases PreviewLeaseAPI) http.HandlerFunc {
	both, lasting, temporary := publicationList(tunnels, leases), tunnelList(tunnels), previewLeaseList(leases)
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("lifetime") {
		case "":
			both(w, r)
		case "lasting":
			lasting(w, r)
		case "temporary":
			temporary(w, r)
		default:
			writeError(w, r, http.StatusBadRequest, "invalid_inventory_query", "lifetime must be temporary or lasting.")
		}
	}
}
