package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/ee/billing"
	"github.com/pinksaucepasta/paperboat/server/internal/httpapi"
)

// The core maps the operator errors of server/ee to the same answers as its own.
func TestOperatorBillingErrorsAreAnsweredAsOperatorErrors(t *testing.T) {
	for err, status := range map[error]int{
		billing.ErrOperatorBillingForbidden: http.StatusForbidden,
		billing.ErrOperatorBillingInvalid:   http.StatusBadRequest,
		billing.ErrOperatorBillingNotFound:  http.StatusNotFound,
		billing.ErrOperatorBillingConflict:  http.StatusConflict,
	} {
		w := httptest.NewRecorder()
		if !httpapi.OperatorMutationError(w, httptest.NewRequest(http.MethodPut, "/v1/admin/config/billing", nil), err) || w.Code != status {
			t.Errorf("%v: %d, want %d", err, w.Code, status)
		}
	}
}
