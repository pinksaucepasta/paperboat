package controlplane

import (
	"context"
	"net/http"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
)

// Golden run 2026-12-17: an edge 401/403 refusal was logged as "edge request rejected code=internal_error", because
// permission_denied (and conflict for 409) is no fault code and ProjectFault collapses unknown codes to internal_error.
func TestEdgeRejectionCodesAreKnown(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusTooManyRequests, http.StatusUpgradeRequired} {
		code := edgeRejectionFaultCode(status)
		if got := supportreport.ProjectFault(context.Background(), "paperboat-server", "http_edge", "http_handler", code, nil).Code; got != code {
			t.Errorf("status %d: code %q is reported as %q", status, code, got)
		}
	}
}
