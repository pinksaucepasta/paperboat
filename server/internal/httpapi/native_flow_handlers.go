package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/flowlog"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
)

// maxNativeFlowBody bounds the flow body read before machine proof (the proof signs the body's hash). A flow is
// well under 1 KiB in practice; a maximal one (every identifier at its limit, a target of JSON-escaped characters)
// is about 2.5 KiB, so 3 KiB each never refuses a full batch of nativeflow.MaxFlows for its size.
const maxNativeFlowBody = nativeflow.MaxFlows * 3 << 10

// resourceUsageNativeFlows accepts a machine's network flow batch (L11 B4) under its machine proof. Flows have their
// own request and transaction, so a flow bug never blocks the usage reports billing depends on.
// limiter bounds uploads per verified machine (config MachineUsageUpload*), before the flows are decoded or stored.
func resourceUsageNativeFlows(identities machineRequestVerifier, flows *flowlog.Service, limiter *ratelimit.Limiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		body, err := io.ReadAll(io.LimitReader(r.Body, maxNativeFlowBody+1))
		if err != nil {
			if expectedHTTPErrorOnly(err, context.Canceled) {
				return
			}
			writeError(w, r, 503, "flows_unavailable", "Flow reporting is temporarily unavailable.", err)
			return
		}
		if len(body) > maxNativeFlowBody {
			writeError(w, r, 400, "invalid_flow_report", "Flow report is invalid.")
			return
		}
		proof, err := base64url.Decode(r.Header.Get("X-Paperboat-Machine-Proof"))
		if err != nil || len(proof) == 0 || identities == nil {
			writeError(w, r, 401, "unauthenticated", "Current signed runtime identity is required.")
			return
		}
		identity, err := identities.VerifyMachineRequest(r.Context(), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), proof, r.Method, r.URL.Path, body)
		if err != nil {
			writeMachineProofFailure(w, r, err, "unauthenticated", "Current signed runtime identity is required.")
			return
		}
		if machineLimited(w, r, limiter, identity.MachineID, "Flow reports are sent too often. Retry after the delay.") {
			return
		}
		// Decoded only after the proof: an unauthenticated body of empty flows would otherwise allocate per element.
		var batch nativeflow.Batch
		decoder := json.NewDecoder(bytes.NewReader(body))
		if decoder.Decode(&batch) != nil || decoder.Decode(&struct{}{}) != io.EOF {
			writeError(w, r, 400, "invalid_flow_report", "Flow report is invalid.")
			return
		}
		receipt, err := flows.Ingest(r.Context(), identity.MachineID, identity.InstallationGeneration, batch)
		switch {
		case errors.Is(err, flowlog.ErrInvalid):
			writeError(w, r, 400, "invalid_flow_report", "Flow report is invalid.")
		case err != nil:
			writeError(w, r, 503, "flows_unavailable", "Flow reporting is temporarily unavailable.", err)
		default:
			writeJSON(w, 200, SuccessResponse{Data: receipt})
		}
	}
}
