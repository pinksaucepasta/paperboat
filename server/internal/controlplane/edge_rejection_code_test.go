package controlplane

import (
	"context"
	"net/http"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
)

// permission_denied (and conflict for 409) is no fault code, and ProjectFault collapses unknown codes to
// internal_error: an edge 401/403 refusal must still log its own code.
func TestEdgeRejectionCodesAreKnown(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusTooManyRequests, http.StatusUpgradeRequired} {
		code := edgeRejectionFaultCode(status)
		if got := supportreport.ProjectFault(context.Background(), "paperboat-server", "http_edge", "http_handler", code, nil).Code; got != code {
			t.Errorf("status %d: code %q is reported as %q", status, code, got)
		}
	}
}
