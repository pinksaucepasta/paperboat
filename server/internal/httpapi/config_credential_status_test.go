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
		{"no assignment", controlplane.ErrConfigNotAssigned, http.StatusNotFound, "config_not_assigned"},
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

// P-09: a deleted or no longer reachable repository is a final 409 on the user read-access and the machine
// repository-access answers; only an uncertain
// provider outcome stays a retryable 503.
func TestConfigRepositoryUnreachableIsFinal(t *testing.T) {
	gone := errors.Join(controlplane.ErrConfigRepositoryUnreachable, errors.New("github repository not found"))
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{gone, http.StatusConflict, "repository_unreachable"},
		{errors.Join(controlplane.ErrConfigRepositoryAccessUncertain, errors.New("github status 502")), http.StatusServiceUnavailable, "access_uncertain"},
	} {
		for route, write := range map[string]func(http.ResponseWriter, *http.Request, error){
			"/v1/config-repositories/r/read-access": writeConfigRepositoryReadAccessError,
			"/v1/config/repository-access":          writeConfigRepositoryAccessIssueError,
		} {
			w := httptest.NewRecorder()
			write(w, httptest.NewRequest(http.MethodPost, route, nil), tc.err)
			var body ErrorResponse
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != tc.status || body.Error.Code != tc.code {
				t.Fatalf("%s %v: got %d %q, want %d %q", route, tc.err, w.Code, body.Error.Code, tc.status, tc.code)
			}
		}
	}
}
