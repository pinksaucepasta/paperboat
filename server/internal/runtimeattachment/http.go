package runtimeattachment

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/server/internal/canonicaljson"
	"github.com/pinksaucepasta/paperboat/server/internal/carrierauth"
	"github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
)

type Handler struct {
	Service      *Service
	Machine      carrierauth.MachineProofVerifier
	Edge         carrierauth.LeaseEdgeRequestVerifier
	OriginHealth OriginHealthRecorder
	// Attachments bounds how often one machine may ask for its carriers; Loops bounds the warnings about one that
	// keeps asking too often. Nil means no bound (tests).
	Attachments, Loops *ratelimit.Limiter
}

var errAttachmentLoop = errors.New("a machine keeps asking for its runtime carriers")

// tooOften answers a machine that asks for its carriers in a loop with 429 and raises one warning an hour for it.
func (h *Handler) tooOften(w http.ResponseWriter, r *http.Request, machineID string) bool {
	if h.Attachments == nil {
		return false
	}
	allowed, wait := h.Attachments.Allow(machineID)
	if allowed {
		return false
	}
	if first, _ := h.Loops.Allow(machineID); first {
		slog.WarnContext(r.Context(), "carrier_attachment_loop", "machine_id", machineID)
		supportreport.CaptureFromContext(context.WithoutCancel(r.Context()), "paperboat-server", "http_other", "http_handler", "carrier_attachment_loop", errAttachmentLoop)
	}
	w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(wait.Seconds())))))
	writeError(w, r, http.StatusTooManyRequests, "rate_limited")
	return true
}

// OriginHealthRecorder stores a machine's report of which tunnel origins are reachable.
type OriginHealthRecorder interface {
	RecordOriginHealth(ctx context.Context, machineID, correlationID string, routes []tunnelv1.OriginRouteReport, now time.Time) error
}

func originHealthReports(request runtimewire.OriginHealthRequest, now time.Time) ([]tunnelv1.OriginRouteReport, bool) {
	if len(request.Routes) == 0 || len(request.Routes) > runtimewire.MaximumOriginHealthRoutes {
		return nil, false
	}
	reports := make([]tunnelv1.OriginRouteReport, 0, len(request.Routes))
	for _, route := range request.Routes {
		report := tunnelv1.OriginRouteReport{TunnelID: route.TunnelID, RouteID: route.RouteID, Code: route.Code, CertificatePin: route.CertificatePin, ObservedAt: now}
		switch route.State {
		case "reachable":
			report.State = "ready"
		case "unreachable":
			report.State = "unreachable"
		}
		codeOK := report.State == "ready" && (route.Code == "" || route.Code == connectorprotocol.OriginUDPOverTCP) ||
			report.State == "unreachable" && (route.Code == "refused" || route.Code == "timeout" || route.Code == "unreachable" || route.Code == "tls" || route.Code == "redirect_loop" || route.Code == "certificate_changed" || route.Code == connectorprotocol.OriginBlocked)
		if report.State == "" || !codeOK || route.CertificatePin != "" && (route.Code != connectorprotocol.OriginTLS || !connectorprotocol.ValidOriginTLSPin(route.CertificatePin)) || route.TunnelID == "" || route.RouteID == "" {
			return nil, false
		}
		reports = append(reports, report)
	}
	return reports, true
}

func decode(raw []byte, out any) error {
	if canonicaljson.RejectDuplicateFields(raw) != nil {
		return ErrInvalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if err := d.Decode(out); err != nil {
		return ErrInvalid
	}
	if d.Decode(&struct{}{}) != io.EOF {
		return ErrInvalid
	}
	return nil
}
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeError(w, r, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	maximum := int64(1 << 20)
	if r.URL.Path == runtimewire.HostPath {
		maximum = 4096
	}
	if r.URL.Path == runtimewire.HostTunnelOriginHealthPath {
		maximum = 128 << 10
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maximum))
	if err != nil {
		writeError(w, r, 400, "invalid_request")
		return
	}
	if r.URL.Path == runtimewire.HostPath {
		var request runtimewire.Request
		if decode(raw, &request) != nil {
			writeError(w, r, 400, "invalid_request")
			return
		}
		diagnostics.Stage(r.Context(), "attach_read") // the access log's steps: where the request's time went
		proof, err := h.Machine.VerifyMachineRequest(r.Context(), r, raw)
		if err != nil {
			if err == carrierauth.ErrUnauthorized {
				writeError(w, r, 401, "device_identity_invalid")
			} else {
				serviceError(w, r, err)
			}
			return
		}
		diagnostics.Stage(r.Context(), "attach_proof")
		if h.tooOften(w, r, proof.MachineID) {
			return
		}
		admission, err := h.Service.Attach(r.Context(), proof, request)
		if err != nil {
			serviceError(w, r, err)
			return
		}
		diagnostics.Stage(r.Context(), "attach_service")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": admission})
		return
	}
	if r.URL.Path == runtimewire.HostTunnelOriginHealthPath {
		var request runtimewire.OriginHealthRequest
		if decode(raw, &request) != nil {
			writeError(w, r, 400, "invalid_request")
			return
		}
		proof, err := h.Machine.VerifyMachineRequest(r.Context(), r, raw)
		if err != nil {
			if err == carrierauth.ErrUnauthorized {
				writeError(w, r, 401, "device_identity_invalid")
			} else {
				serviceError(w, r, err)
			}
			return
		}
		now := time.Now().UTC()
		reports, ok := originHealthReports(request, now)
		if proof.Validate() != nil || !ok {
			writeError(w, r, 400, "invalid_request")
			return
		}
		if err := h.OriginHealth.RecordOriginHealth(r.Context(), proof.MachineID, proof.OperationID, reports, now); err != nil {
			serviceError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.URL.Path == runtimewire.HostTunnelsPath {
		var request runtimewire.TunnelsRequest
		if decode(raw, &request) != nil {
			writeError(w, r, 400, "invalid_request")
			return
		}
		proof, err := h.Machine.VerifyMachineRequest(r.Context(), r, raw)
		if err != nil {
			if err == carrierauth.ErrUnauthorized {
				writeError(w, r, 401, "device_identity_invalid")
			} else {
				serviceError(w, r, err)
			}
			return
		}
		tunnels, err := h.Service.Tunnels(r.Context(), proof, request)
		if err != nil {
			serviceError(w, r, err)
			return
		}
		gone, err := h.Service.GoneRoutes(r.Context(), proof, request.Captured)
		if err != nil {
			serviceError(w, r, err)
			return
		}
		raw, err := json.Marshal(map[string]any{"data": map[string]any{"tunnels": tunnels, "gone_routes": gone}})
		if err != nil || len(raw) > connectorprotocol.MaximumSnapshotBytes {
			serviceError(w, r, errors.Join(ErrUnavailable, err, errors.New("engine tunnel list could not be encoded within the size limit")))
			return
		}
		_, _ = w.Write(raw)
		return
	}
	if r.URL.Path == nodemesh.HoldersPath {
		h.serveHolders(w, r, raw)
		return
	}
	if r.URL.Path != runtimewire.EdgePullPath && r.URL.Path != runtimewire.EdgeObservePath && r.URL.Path != runtimewire.EdgeTunnelChangesPath {
		writeError(w, r, 404, "not_found")
		return
	}
	var request runtimewire.EdgeRequest
	if decode(raw, &request) != nil {
		writeError(w, r, 400, "invalid_request")
		return
	}
	// The shared verifier names the epoch header explicitly. This endpoint's
	// process_epoch field is its wire spelling; supply it as a candidate only
	// when absent, then let the verifier check the credential and current DB epoch.
	verifiedRequest := r.Clone(r.Context())
	if len(verifiedRequest.Header.Values("X-Paperboat-Edge-Process-Epoch")) == 0 {
		verifiedRequest.Header.Set("X-Paperboat-Edge-Process-Epoch", request.ProcessEpoch)
	}
	edge, err := h.Edge.VerifyLeaseEdgeRequest(r.Context(), verifiedRequest, raw)
	if err != nil {
		if err == carrierauth.ErrUnauthorized {
			writeError(w, r, 401, "edge_identity_invalid")
		} else {
			serviceError(w, r, err)
		}
		return
	}
	if edge.NodeID != request.NodeID || edge.ProcessEpoch != request.ProcessEpoch {
		writeError(w, r, 401, "edge_identity_invalid")
		return
	}
	if r.URL.Path == runtimewire.EdgeTunnelChangesPath {
		if len(request.Observations) != 0 || !runtimewire.HasCapability(request.Capabilities, runtimewire.CapabilityEndpoints) || !runtimewire.ValidCapabilities(request.Capabilities) || request.WaitMilliseconds < 0 || request.WaitMilliseconds > runtimewire.MaximumChangeWaitMilliseconds {
			writeError(w, r, 400, "invalid_request")
			return
		}
		changes, err := h.Service.TunnelChanges(r.Context(), edge, request.Capabilities, request.Since, time.Duration(request.WaitMilliseconds)*time.Millisecond)
		if err != nil {
			serviceError(w, r, err)
			return
		}
		_ = json.NewEncoder(w).Encode(changes)
		return
	}
	if r.URL.Path == runtimewire.EdgePullPath {
		if len(request.Observations) != 0 {
			writeError(w, r, 400, "invalid_request")
			return
		}
		answer, err := h.Service.PullSince(r.Context(), edge, request.Capabilities, request.Since)
		if err != nil {
			serviceError(w, r, err)
			return
		}
		encoded, err := json.Marshal(answer)
		if err != nil {
			serviceError(w, r, err)
			return
		}
		if len(encoded) > connectorprotocol.MaximumSnapshotBytes {
			cause := errors.Join(ErrUnavailable, errors.New("runtime carrier response exceeds size limit"))
			serviceError(w, r, cause)
			return
		}
		_, _ = w.Write(encoded)
		return
	}
	if len(request.Capabilities) != 0 {
		writeError(w, r, 400, "invalid_request")
		return
	}
	err = h.Service.Observe(r.Context(), edge, request.Observations)
	var stale StaleObservations
	if errors.As(err, &stale) {
		_ = json.NewEncoder(w).Encode(runtimewire.ObservationAnswer{StaleRouteIDs: stale.Routes})
		return
	}
	if err != nil {
		serviceError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func serviceError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case err == ErrInvalid:
		writeError(w, r, 400, "invalid_request")
	case err == ErrStale:
		writeError(w, r, 409, "runtime_carrier_stale")
	default:
		statusErr := supportreport.WithDiagnosticStatus(http.StatusServiceUnavailable, err)
		if err == ErrUnavailable {
			statusErr = supportreport.WithExpectedRetryableStatus(http.StatusServiceUnavailable, err)
		}
		operation := "http_other"
		if r.URL.Path == runtimewire.EdgePullPath || r.URL.Path == runtimewire.EdgeObservePath || r.URL.Path == runtimewire.EdgeTunnelChangesPath {
			operation = "http_edge"
		}
		// A caller that hung up (a replaced edge cancels its in-flight calls as it exits) met no outage.
		if !errors.Is(r.Context().Err(), context.Canceled) {
			supportreport.CaptureFromContext(r.Context(), "paperboat-server", operation, "service_error", "carrier_unavailable", statusErr)
		}
		writeError(w, r, 503, "runtime_carrier_unavailable")
	}
}
func writeError(w http.ResponseWriter, r *http.Request, status int, code string) {
	httpaccess.NoteCode(r.Context(), code)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": "Runtime carrier request could not be completed.", "retryable": status == 503}})
}
