package edgehttp

import (
	"net/http"

	"github.com/pinksaucepasta/paperboat/edge/internal/maintenance"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	shared "github.com/pinksaucepasta/paperboat/shared/maintenance"
)

// maintenanceRetrySeconds is how soon a visitor's page, and a crawler, asks again.
const maintenanceRetrySeconds = 60

// Maintenance answers every request for a tunnel with the maintenance page while it is on, and ends what is under way when it
// goes on (a WebSocket, a stream, a browser terminal).
func Maintenance(state *maintenance.State, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if state.On() {
			writeMaintenance(w, r)
			return
		}
		ctx, cancel := state.Serving(r.Context())
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// writeMaintenance is not noted as an error page: an operator switched it on, nothing failed.
func writeMaintenance(w http.ResponseWriter, r *http.Request) {
	httpaccess.MarkReported(r.Context())
	ref := writerSupportReference(w)
	if ref == "" {
		ref = newReference()
	}
	writeRefusalBody(w, r, http.StatusServiceUnavailable, shared.Code, shared.TunnelTitle, shared.TunnelMessage, maintenanceRetrySeconds, "", "", ref)
}
