package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/teaminbox"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/operationrevocation"
)

func helperRevocations(edge *controlplane.EdgeService, identities *controlplane.EnrollmentService, inbox *teaminbox.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		maxBody := int64(operationrevocation.MaxLiveJTIs*160 + operationrevocation.MaxHeldDeliveries*320)
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		if err != nil || int64(len(body)) > maxBody {
			writeError(w, r, http.StatusBadRequest, "validation_failed", "Request body must match the documented schema.")
			return
		}
		decoder := json.NewDecoder(bytes.NewReader(body))
		var input struct {
			ActiveJTIs     []string                           `json:"active_jtis"`
			HeldDeliveries []operationrevocation.HeldDelivery `json:"held_deliveries"`
			// SignedInSession is the machine's pb sign-in, sent when it changed; "" is none.
			SignedInSession *string `json:"signed_in_session"`
		}
		var extra any
		if decoder.Decode(&input) != nil || decoder.Decode(&extra) != io.EOF {
			writeError(w, r, http.StatusBadRequest, "validation_failed", "Request body must match the documented schema.")
			return
		}
		parts := strings.Fields(r.Header.Get("Authorization"))
		proof, proofErr := base64url.Decode(r.Header.Get("X-Paperboat-Machine-Proof"))
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || proofErr != nil || len(proof) == 0 {
			writeError(w, r, http.StatusUnauthorized, "credential_invalid", "Helper identity is invalid.")
			return
		}
		identity, err := identities.VerifyHelperRequest(r.Context(), parts[1], proof, r.Method, r.URL.Path, body)
		if err != nil {
			writeMachineProofFailure(w, r, err, "credential_invalid", "Helper identity is invalid.")
			return
		}
		jtis, err := edge.OperationRevocations(r.Context(), identity.EnvironmentID, input.ActiveJTIs)
		if errors.Is(err, operationrevocation.ErrLiveJTIsInvalid) {
			writeError(w, r, http.StatusBadRequest, "validation_failed", "active_jtis must contain the bounded list of live operation credential IDs.")
			return
		}
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "provider_unavailable", "Revocation state is temporarily unavailable.", err)
			return
		}
		ended, err := edge.UncollectableDeliveries(r.Context(), identity.EnvironmentID, input.HeldDeliveries)
		if errors.Is(err, operationrevocation.ErrHeldDeliveriesInvalid) {
			writeError(w, r, http.StatusBadRequest, "validation_failed", "held_deliveries must contain the bounded list of deliveries the machine holds for apps.")
			return
		}
		if err != nil {
			// Revocations must reach the host whatever happens to files that wait; it asks again.
			slog.WarnContext(r.Context(), "held deliveries were not checked", "environment_id", identity.EnvironmentID, "error", err.Error())
		}
		var ready []string
		signInSaved := false
		if inbox != nil {
			ids := make([]string, len(input.HeldDeliveries))
			for i, held := range input.HeldDeliveries {
				ids[i] = held.DeliveryID
			}
			states, err := inbox.HeldRequests(r.Context(), identity.MachineID, ids)
			if err != nil {
				slog.WarnContext(r.Context(), "held sends were not checked", "machine_id", identity.MachineID, "error", err.Error())
			}
			for id, state := range states {
				switch state {
				case teaminbox.HeldEnded:
					ended = append(ended, id)
				case teaminbox.HeldReady:
					ready = append(ready, id)
				}
			}
			if input.SignedInSession != nil {
				if err := inbox.ReportSignIn(r.Context(), identity.MachineID, *input.SignedInSession); err != nil {
					slog.WarnContext(r.Context(), "the machine's sign-in was not saved", "machine_id", identity.MachineID, "error", err.Error())
				} else {
					signInSaved = true
				}
			}
		}
		writeJSON(w, http.StatusOK, struct {
			JTIs            []string `json:"jtis"`
			EndedDeliveries []string `json:"ended_deliveries,omitempty"`
			ReadyDeliveries []string `json:"ready_deliveries,omitempty"`
			SignInSaved     bool     `json:"sign_in_saved,omitempty"`
		}{JTIs: jtis, EndedDeliveries: ended, ReadyDeliveries: ready, SignInSaved: signInSaved})
	}
}
