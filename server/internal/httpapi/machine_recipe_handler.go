package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/recipes"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
)

const machineRecipeBodyLimit = 256 << 10

type machineRecipeReader interface {
	MachineRecipeForMachine(ctx context.Context, machineID string) (recipes.MachineRecipeAnswer, error)
}

// machineRecipe returns the recipe of the machine that proves its identity, as POST /v1/machine-events/wait
// authenticates it: the renewable machine identity plus a detached proof over the method, path and the
// exact body ({}), with Idempotency-Key as the proof's operation. No bearer or recipe session reaches it:
// the machine is chosen only by the verified proof, so a caller gets its own machine's recipe or nothing.
func machineRecipe(service machineRecipeReader, identities machineRequestVerifier) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || contentType != "application/json" {
			writeError(w, r, http.StatusUnsupportedMediaType, "invalid_content_type", "Content-Type must be application/json.")
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, machineRecipeBodyLimit+1))
		if err != nil || len(body) == 0 || len(body) > machineRecipeBodyLimit {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Machine recipe request is invalid.")
			return
		}
		var request struct{}
		decoder := json.NewDecoder(strings.NewReader(string(body))) // receivers ignore unknown fields (TestNoNewStrictReceivers)
		if decoder.Decode(&request) != nil || decoder.Decode(&struct{}{}) != io.EOF {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Machine recipe request is invalid.")
			return
		}
		proofValues := r.Header.Values("X-Paperboat-Machine-Proof")
		identityValues := r.Header.Values("X-Paperboat-Machine-Identity")
		operationValues := r.Header.Values("Idempotency-Key")
		if len(proofValues) != 1 || len(identityValues) != 1 || len(operationValues) != 1 || strings.TrimSpace(operationValues[0]) == "" {
			writeError(w, r, http.StatusUnauthorized, "machine_identity_required", "A current machine identity is required.")
			return
		}
		proof, err := base64url.Decode(strings.TrimSpace(proofValues[0]))
		if err != nil || len(proof) == 0 {
			writeError(w, r, http.StatusUnauthorized, "machine_identity_invalid", "The machine identity could not be verified.")
			return
		}
		claims, err := identities.VerifyMachineRequest(r.Context(), strings.TrimSpace(identityValues[0]), proof, r.Method, r.URL.Path, body)
		if err != nil {
			if machineNotActive(err) {
				// The server-signed identity names a machine that was removed: its recipe no longer applies.
				logHTTPRejection(r, http.StatusUnauthorized, "machine_not_active", err)
				writeError(w, r, http.StatusUnauthorized, "machine_not_active", "This machine was removed from Paperboat.")
				return
			}
			writeMachineProofFailure(w, r, err, "machine_identity_invalid", "The machine identity could not be verified.")
			return
		}
		if claims.MachineID == "" || claims.OperationID != strings.TrimSpace(operationValues[0]) {
			logHTTPRejection(r, http.StatusForbidden, "machine_recipe_forbidden", nil)
			writeError(w, r, http.StatusForbidden, "machine_recipe_forbidden", "This machine cannot read a recipe.")
			return
		}
		answer, err := service.MachineRecipeForMachine(r.Context(), claims.MachineID)
		switch {
		case expectedHTTPErrorOnly(err, recipes.ErrNotRecipeMachine):
			writeError(w, r, http.StatusNotFound, "not_recipe_machine", "This machine was not paired from a recipe.")
		case expectedHTTPErrorOnly(err, recipes.ErrRevoked):
			writeError(w, r, http.StatusNotFound, "recipe_revoked", "This machine's recipe was revoked.")
		case err != nil:
			writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
		default:
			writeJSON(w, http.StatusOK, answer)
		}
	}
}

// machineNotActive reports a proof refused because the credential's machine is no longer active. That check
// runs after the server-signed identity verified, so it is never answered for a forged identity. A machine-control
// credential reads "machine_not_active[; helper <reason>]"; a helper credential (what paperboatd's recipe fetch
// sends) falls back and reads "<control reason>; helper machine_not_active" (controlplane.inactiveHelperReason; a
// helper replaced on a live machine is helper_not_active and keeps the ENV).
func machineNotActive(err error) bool {
	if errors.Is(err, controlplane.ErrClockSkew) {
		return false
	}
	reason := controlplane.ProofRejectionReason(err)
	return reason == "machine_not_active" || strings.HasPrefix(reason, "machine_not_active; ") || strings.HasSuffix(reason, "; helper machine_not_active")
}
