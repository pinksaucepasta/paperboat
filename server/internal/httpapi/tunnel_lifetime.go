package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

// A tunnel is temporary while only its lease keeps it, and lasting otherwise. Both have the same API; only what starts and
// ends a lease is the lease service's (tunnellease).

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
func tunnelByLifetime(leases TunnelLeaseAPI, temporary, lasting http.Handler) http.Handler {
	if leases == nil {
		return lasting
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		is, err := leases.Temporary(r.Context(), tunnelIDFromPath(r))
		switch {
		case err != nil:
			writeTunnelError(w, r, err)
		case is:
			temporary.ServeHTTP(w, r)
		case r.Header.Get(tunnelv1.EndLeaseHeader) != "":
			writeTunnelError(w, r, tunnellease.ErrPermanent)
		default:
			lasting.ServeHTTP(w, r)
		}
	})
}
