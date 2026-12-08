package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
)

// GO-6N: POST /v1/config/credentials answered 503 for rejected machine proofs, so a reused proof or a
// refused identity counted as server 5xx in route health. Only store/signing failures may be 503.
func TestConfigCredentialIssueFailureStatus(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"operation replay", controlplane.ErrConfigCredentialReplay, http.StatusConflict, "operation_conflict"},
		{"used proof nonce", controlplane.ErrHelperProof, http.StatusUnauthorized, "credential_invalid"},
		{"identity rejected", controlplane.ProofRejection{Reason: "control_credential_mismatch"}, http.StatusUnauthorized, "credential_invalid"},
		{"identity superseded wrapped", fmt.Errorf("verify: %w", controlplane.ProofRejection{Reason: "control_session_superseded"}), http.StatusUnauthorized, "credential_invalid"},
		{"clock skew", controlplane.ErrClockSkew, http.StatusBadRequest, "clock_skew"},
		{"invalid request", controlplane.ErrConfigCredentialInvalid, http.StatusUnauthorized, "credential_invalid"},
		{"store failure", errors.New("connection reset by peer"), http.StatusServiceUnavailable, "configuration_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			writeConfigCredentialIssueFailure(w, httptest.NewRequest(http.MethodPost, "/v1/config/credentials", nil), tc.err)
			var body ErrorResponse
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != tc.status || body.Error.Code != tc.code {
				t.Fatalf("got %d %q, want %d %q", w.Code, body.Error.Code, tc.status, tc.code)
			}
		})
	}
}
