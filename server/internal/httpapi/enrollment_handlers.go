package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
)

func helperIdentityRenew(service *controlplane.EnrollmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 4097))
		if err != nil || len(body) > 4096 {
			writeError(w, r, http.StatusBadRequest, "validation_failed", "Request body must match the documented schema.")
			return
		}
		var input struct {
			OperationID string `json:"operation_id"`
		}
		decoder := json.NewDecoder(bytes.NewReader(body))
		var extra any
		if decoder.Decode(&input) != nil || decoder.Decode(&extra) != io.EOF || len(input.OperationID) < 8 || len(input.OperationID) > 128 {
			writeError(w, r, http.StatusBadRequest, "validation_failed", "Request body must match the documented schema.")
			return
		}
		proof, proofErr := base64url.Decode(r.Header.Get("X-Paperboat-Machine-Proof"))
		if proofErr != nil || len(proof) == 0 || len(proof) > 16<<10 || r.Header.Get("Authorization") != "" {
			noStore(w)
			writeError(w, r, http.StatusUnauthorized, "credential_invalid", "Helper identity renewal is unavailable.")
			return
		}
		identity, err := service.Renew(r.Context(), proof, body)
		if err != nil {
			writeHelperRenewalFailure(w, r, err)
			return
		}
		noStore(w)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: identity})
	}
}

// writeHelperRenewalFailure answers a refused identity renewal. A proof signed with a clock outside the server's window
// is clock_skew (400, with the server's time), not 401: 401 here means the machine or its credential is gone and the
// client stops renewing for it, which a machine whose clock is merely off must never be.
func writeHelperRenewalFailure(w http.ResponseWriter, r *http.Request, err error) {
	noStore(w)
	switch {
	case errors.Is(err, controlplane.ErrUsageOperationConflict):
		writeError(w, r, http.StatusConflict, "operation_id_conflict", "Helper identity renewal is unavailable.")
	case errors.Is(err, controlplane.ErrClockSkew):
		logHTTPRejection(r, http.StatusBadRequest, "clock_skew", err)
		writeClockSkewAnswer(w, r)
	case errors.Is(err, controlplane.ErrHelperProof), errors.Is(err, controlplane.ErrEnrollmentInvalid):
		// needs_login is final: the client stops renewing this credential until the machine signs in (pairs) again.
		logHTTPRejection(r, http.StatusUnauthorized, renewalNeedsLoginCode, err)
		writeError(w, r, http.StatusUnauthorized, renewalNeedsLoginCode, renewalNeedsLoginMessage)
	default:
		writeError(w, r, http.StatusServiceUnavailable, "authorization_unavailable", "Helper identity renewal is temporarily unavailable.", err)
	}
}

func helperEnrollmentExchange(service *controlplane.EnrollmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Credential string `json:"credential"`
			PublicKey  string `json:"public_key"`
		}
		if !decodeClientJSON(w, r, &input) {
			return
		}
		noteBodyCredential(r.Context(), input.Credential)
		publicKey, decodeErr := base64url.Decode(input.PublicKey)
		if decodeErr != nil {
			noStore(w)
			writeError(w, r, http.StatusUnauthorized, "credential_invalid", "Helper enrollment is unavailable.")
			return
		}
		identity, err := service.Exchange(r.Context(), input.Credential, publicKey)
		if err != nil {
			if errors.Is(err, controlplane.ErrEnrollmentUsed) {
				writeError(w, r, http.StatusConflict, "credential_replayed", "Helper enrollment is unavailable.")
				return
			}
			if errors.Is(err, controlplane.ErrEnrollmentInvalid) {
				logHTTPRejection(r, http.StatusUnauthorized, "credential_invalid", err)
				writeError(w, r, http.StatusUnauthorized, "credential_invalid", "Helper enrollment is unavailable.")
				return
			}
			writeError(w, r, http.StatusServiceUnavailable, "authorization_unavailable", "Helper enrollment is temporarily unavailable.", err)
			return
		}
		noStore(w)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: identity})
	}
}
