package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
)

func TestListServicesRejectsInvalidKind(t *testing.T) {
	handler := services(nil)
	for _, query := range []string{"kind=bogus", "kind=host&kind=subnet"} {
		req := httptest.NewRequest(http.MethodGet, "/v1/services?"+query, nil)
		req = req.WithContext(context.WithValue(req.Context(), authContextKey{}, principal{User: auth.User{ID: "usr_1"}}))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 (body=%s)", query, rec.Code, rec.Body.String())
		}
	}
}
