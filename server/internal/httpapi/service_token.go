package httpapi

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/nodeauth"
)

// serviceTokenGuard lets a request through only with this one scoped bearer credential (a machine caller of one route:
// the status Worker reading the node inventory, a canary host writing its health report). It compares SHA-256 digests in
// constant time; with no token configured the route is not registered at all (callers check before wiring it).
func serviceTokenGuard(token, code, message string, next http.HandlerFunc) http.HandlerFunc {
	want := sha256.Sum256([]byte(token))
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		got := sha256.Sum256([]byte(nodeauth.Bearer(r)))
		if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			writeError(w, r, http.StatusUnauthorized, code, message)
			return
		}
		next(w, r)
	}
}
