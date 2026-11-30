package runtime

import (
	"net/http"

	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// adoptSupportReference puts the control plane's Support-Reference on the
// request context so the device's reports about this request carry the same
// ID as the server's. The value is validated (support_ plus a version 4 UUID),
// diagnostic only, and never used for authorization; anything else is ignored.
func adoptSupportReference(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if reference := r.Header.Get(supportref.Header); supportref.Valid(reference) && supportref.FromContext(r.Context()) == "" {
			r = r.WithContext(supportref.WithContext(r.Context(), reference))
		}
		next.ServeHTTP(w, r)
	})
}
