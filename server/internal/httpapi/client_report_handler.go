package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/clientreport"
)

// clientReport takes one error report of pb or the app on a self-hosted server, from a signed-in pb or app
// (diagnostics:upload) or from a paired machine by its own identity, whose background service has no sign-in. A
// report outside the clients' fixed words is refused, and it is always stored as the sender's own. machine and
// account bound the reports per sign-in or machine and per account.
func clientReport(reports *supportreport.Service, devices *auth.DeviceService, identities machineRequestVerifier, machine, account *ratelimit.Limiter) http.HandlerFunc {
	const tooOften = "Error reports are sent too often. Retry after the delay."
	take := func(w http.ResponseWriter, r *http.Request, sender, owner string, body []byte) {
		if machineLimited(w, r, machine, sender, tooOften) || machineLimited(w, r, account, owner, tooOften) {
			return
		}
		var report clientreport.Report
		if json.Unmarshal(body, &report) != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Request body must be valid JSON.")
			return
		}
		if !report.Valid() {
			writeError(w, r, http.StatusBadRequest, "validation_failed", "The error report is invalid.")
			return
		}
		reports.CaptureClient(r.Context(), owner, report)
		w.WriteHeader(http.StatusNoContent)
	}
	read := func(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
		body, err := io.ReadAll(io.LimitReader(r.Body, clientreport.MaxBytes+1))
		if err != nil || len(body) > clientreport.MaxBytes || r.Header.Get("Content-Type") != "application/json" {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Request must contain bounded application/json.")
			return nil, false
		}
		return body, true
	}
	signedIn := requireBearerAuth(devices, requireScope("diagnostics:upload", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, _ := principalFromContext(r.Context())
		if principal.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "CLI authentication is required.")
			return
		}
		if body, ok := read(w, r); ok {
			take(w, r, principal.Client.SessionID, principal.User.ID, body)
		}
	})))
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		identity := strings.TrimSpace(r.Header.Get("X-Paperboat-Machine-Identity"))
		if identity == "" || identities == nil {
			signedIn.ServeHTTP(w, r)
			return
		}
		body, ok := read(w, r)
		if !ok {
			return
		}
		proof, err := base64url.Decode(strings.TrimSpace(r.Header.Get("X-Paperboat-Machine-Proof")))
		if err != nil || len(proof) == 0 {
			writeError(w, r, http.StatusUnauthorized, "machine_identity_invalid", "The machine identity could not be verified.")
			return
		}
		claims, err := identities.VerifyMachineRequest(r.Context(), identity, proof, r.Method, r.URL.Path, body)
		if err != nil {
			writeMachineProofFailure(w, r, err, "machine_identity_invalid", "The machine identity could not be verified.")
			return
		}
		if claims.MachineID == "" || claims.UserID == "" || claims.OperationID != strings.TrimSpace(r.Header.Get("Idempotency-Key")) {
			writeError(w, r, http.StatusUnauthorized, "machine_identity_invalid", "The machine identity could not be verified.")
			return
		}
		bindSupportOwner(r.Context(), claims.UserID)
		take(w, r, claims.MachineID, claims.UserID, body)
	}
}
