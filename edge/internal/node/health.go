// Package node holds the edge node's lifecycle state (starting, ready, draining, stopped) and its
// connector capacity. The Manager assigns connectors up to capacity and drains by fencing new
// assignments and waiting for existing streams to finish.
package node

import (
	"encoding/json"
	"net/http"

	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
)

func (s *State) HealthHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, r *http.Request) {
		httpaccess.MarkReported(r.Context()) // a 503 here is the node's state, not a failure to report
		writeHealth(w, s.Snapshot(), false)
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		httpaccess.MarkReported(r.Context())
		writeHealth(w, s.Snapshot(), true)
	})
	return mux
}

func writeHealth(w http.ResponseWriter, snapshot Snapshot, readiness bool) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if (readiness && !snapshot.Ready) || (!readiness && !snapshot.Live) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	_ = json.NewEncoder(w).Encode(snapshot)
}
