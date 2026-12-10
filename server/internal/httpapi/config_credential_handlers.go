package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
)

func configCredentialIssue(service *controlplane.ConfigCredentialService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		body, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
		if err != nil || len(body) > 1<<20 || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Request is invalid.")
			return
		}
		var input struct{}
		decoder := json.NewDecoder(bytes.NewReader(body))
		if decoder.Decode(&input) != nil || !errors.Is(decoder.Decode(&struct{}{}), io.EOF) {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Request is invalid.")
			return
		}
		proof, err := base64url.Decode(r.Header.Get("X-Paperboat-Machine-Proof"))
		if err != nil {
			writeError(w, r, http.StatusUnauthorized, "credential_invalid", "Credential is invalid.")
			return
		}
		result, err := service.Issue(r.Context(), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), proof, body, r.Method, r.URL.Path)
		if err != nil {
			writeConfigCredentialIssueFailure(w, r, err)
			return
		}
		noStore(w)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: result})
	}
}

// writeConfigCredentialIssueFailure maps a refused issuance (GO-6N). A rejected machine proof, including a reused
// proof nonce (ErrHelperProof), is the caller's credential, not an outage: it gets the same answer as every other
// machine-proof route (writeMachineProofFailure: 400 clock_skew, 401 for a rejected proof). Only store/signing
// failures stay 503. A machine without an eligible assignment gets 404 config_not_assigned (not retryable, not logged
// as a rejection): it is the normal state of most machines.
func writeConfigCredentialIssueFailure(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, controlplane.ErrConfigCredentialReplay):
		writeError(w, r, http.StatusConflict, "operation_conflict", "Credential operation conflicts with an existing request.")
	case errors.Is(err, controlplane.ErrConfigNotAssigned):
		// An answer, not a refusal: most machines have no config repository, and their workers ask again only when
		// the config topic moves. No rejection log or support record for each of them.
		r = r.WithContext(context.WithValue(r.Context(), quietRefusalKey{}, true))
		writeError(w, r, http.StatusNotFound, "config_not_assigned", "This machine has no configuration sync assignment.")
	case errors.Is(err, controlplane.ErrConfigCredentialInvalid):
		logHTTPRejection(r, http.StatusUnauthorized, "credential_invalid", err)
		writeError(w, r, http.StatusUnauthorized, "credential_invalid", "Credential is invalid.")
	case machineProofRejected(err):
		writeMachineProofFailure(w, r, err, "credential_invalid", "Credential is invalid.")
	default:
		writeError(w, r, http.StatusServiceUnavailable, "configuration_unavailable", "Configuration credential issuance is temporarily unavailable.", err)
	}
}
