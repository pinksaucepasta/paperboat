package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/server/internal/operator"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
)

func TestOperatorReadStatusRequiresPureExpectedError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		code int
		kind string
	}{
		{name: "wrapped invalid input", err: fmt.Errorf("request: %w", operator.ErrInvalid), code: http.StatusBadRequest, kind: "invalid_request"},
		{name: "pure denial", err: operator.ErrForbidden, code: http.StatusForbidden, kind: "forbidden"},
		{name: "repeated pure denial", err: errors.Join(operator.ErrForbidden, operator.ErrForbidden), code: http.StatusForbidden, kind: "forbidden"},
		{name: "denial with database failure", err: errors.Join(operator.ErrForbidden, syscall.EIO), code: http.StatusServiceUnavailable, kind: "operator_unavailable"},
		{name: "missing with transport failure", err: errors.Join(operator.ErrNotFound, syscall.ECONNRESET), code: http.StatusServiceUnavailable, kind: "operator_unavailable"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			writeOperatorReadError(response, httptest.NewRequest(http.MethodGet, "/v1/admin/accounts", nil), test.err)
			if response.Code != test.code {
				t.Fatalf("status=%d, want %d; body=%s", response.Code, test.code, response.Body.String())
			}
			var body ErrorResponse
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.Error.Code != test.kind {
				t.Fatalf("error code=%q, want %q", body.Error.Code, test.kind)
			}
			if strings.Contains(response.Body.String(), "input/output error") || strings.Contains(response.Body.String(), "connection reset") {
				t.Fatal("operational cause leaked into public response")
			}
		})
	}
}
