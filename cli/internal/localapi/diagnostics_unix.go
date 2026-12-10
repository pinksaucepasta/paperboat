package localapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

func (s *Server) serveDiagnostics(writer http.ResponseWriter, request *http.Request, requestID string) {
	if s.config.Diagnostics == nil {
		writeError(writer, http.StatusNotImplemented, requestID, "capability_required", "diagnostics are unavailable")
		return
	}
	timeout := s.config.Timeout
	if request.URL.Path == "/v1/bugreports" {
		timeout = bugreportTimeout
	}
	requestCtx, cancel := context.WithTimeout(request.Context(), timeout)
	defer cancel()
	request = request.WithContext(requestCtx)
	switch request.URL.Path {
	case "/v1/diagnostics":
		if request.Method != http.MethodGet {
			writer.Header().Set("Allow", http.MethodGet)
			writeError(writer, http.StatusMethodNotAllowed, requestID, "method_not_allowed", "diagnostic snapshot method not allowed")
			return
		}
		if request.URL.RawQuery != "" || request.ContentLength != 0 || request.Header.Get("Content-Type") != "" {
			writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "diagnostic snapshot request is invalid")
			return
		}
		snapshot, err := s.config.Diagnostics.Diagnostics(request.Context())
		if err == nil {
			err = snapshot.Validate()
		}
		if err != nil {
			errorreport.Current().CaptureFailure(request.Context(), "paperboatd", "diagnostic", "diagnostic_storage", "diagnostic_storage_unavailable", err)
			writeError(writer, http.StatusServiceUnavailable, requestID, "diagnostics_unavailable", "diagnostics are unavailable")
			return
		}
		writeDiagnosticJSON(writer, requestID, snapshot)
	case "/v1/diagnostics/bugreport-marker":
		if request.Method != http.MethodPost {
			writer.Header().Set("Allow", http.MethodPost)
			writeError(writer, http.StatusMethodNotAllowed, requestID, "method_not_allowed", "bugreport marker method not allowed")
			return
		}
		if request.URL.RawQuery != "" || request.Header.Get("Content-Type") != "application/json" || request.ContentLength < 0 || request.ContentLength > maxJSONBytes {
			writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "bugreport marker request is invalid")
			return
		}
		var marker BugreportMarker
		if err := decodeStrictJSON(io.LimitReader(request.Body, maxJSONBytes+1), &marker); err != nil || marker.Validate() != nil {
			writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "bugreport marker is invalid")
			return
		}
		if err := s.config.Diagnostics.RecordBugreportMarker(request.Context(), marker.Phase); err != nil {
			errorreport.Current().CaptureFailure(request.Context(), "paperboatd", "bugreport", "diagnostic_storage", "diagnostic_storage_unavailable", err)
			writeError(writer, http.StatusServiceUnavailable, requestID, "diagnostics_unavailable", "bugreport marker could not be recorded")
			return
		}
		writer.Header().Set("X-Paperboat-Protocol", ProtocolV1)
		writer.WriteHeader(http.StatusNoContent)
	case "/v1/bugreports":
		if request.Method != http.MethodPost {
			writer.Header().Set("Allow", http.MethodPost)
			writeError(writer, http.StatusMethodNotAllowed, requestID, "method_not_allowed", "bugreport method not allowed")
			return
		}
		if request.URL.RawQuery != "" || request.ContentLength != 0 || request.Header.Get("Content-Type") != "" {
			writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "bugreport request is invalid")
			return
		}
		bundle, err := s.config.Diagnostics.CreateBugreport(request.Context())
		if err == nil {
			err = bundle.Validate()
		}
		if err != nil {
			errorreport.Current().CaptureFailure(request.Context(), "paperboatd", "bugreport", "diagnostic_storage", "diagnostic_storage_unavailable", err)
			writeError(writer, http.StatusServiceUnavailable, requestID, "bugreport_unavailable", "bugreport could not be created")
			return
		}
		writeDiagnosticJSON(writer, requestID, bundle)
	case "/v1/reporting-drops":
		source, ok := s.config.Diagnostics.(reportingDropsSource)
		if !ok {
			writeError(writer, http.StatusNotFound, requestID, "not_found", "local API resource not found")
			return
		}
		if request.Method != http.MethodGet {
			writer.Header().Set("Allow", http.MethodGet)
			writeError(writer, http.StatusMethodNotAllowed, requestID, "method_not_allowed", "reporting drops method not allowed")
			return
		}
		if request.URL.RawQuery != "" || request.ContentLength != 0 || request.Header.Get("Content-Type") != "" {
			writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "reporting drops request is invalid")
			return
		}
		report, err := source.ReportingDrops(request.Context())
		if err != nil {
			writeError(writer, http.StatusServiceUnavailable, requestID, "diagnostics_unavailable", "diagnostics are unavailable")
			return
		}
		writeDiagnosticJSON(writer, requestID, report)
	case "/v1/reporting-handoff":
		serveReportingHandoff(writer, request, requestID, s.config.Diagnostics)
	default:
		writeError(writer, http.StatusNotFound, requestID, "not_found", "local API resource not found")
	}
}

// serveReportingHandoff takes the error-reporting envelopes of a CLI process that is exiting. The peer passed the
// diagnostics authorization; the body is bounded and strictly decoded, and the sink forwards only to its own backend.
func serveReportingHandoff(writer http.ResponseWriter, request *http.Request, requestID string, service DiagnosticService) {
	sink, ok := service.(reportingHandoffSink)
	if !ok {
		writeError(writer, http.StatusNotFound, requestID, "not_found", "local API resource not found")
		return
	}
	if request.Method != http.MethodPost {
		writer.Header().Set("Allow", http.MethodPost)
		writeError(writer, http.StatusMethodNotAllowed, requestID, "method_not_allowed", "reporting hand-off method not allowed")
		return
	}
	if request.URL.RawQuery != "" || request.Header.Get("Content-Type") != "application/json" || request.ContentLength <= 0 || request.ContentLength > maxHandoffRequestBytes {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "reporting hand-off request is invalid")
		return
	}
	var handoff ReportingHandoff
	if err := decodeStrictJSON(io.LimitReader(request.Body, maxHandoffRequestBytes+1), &handoff); err != nil || handoff.Validate() != nil {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "reporting hand-off is invalid")
		return
	}
	if err := sink.AcceptReports(handoff.Envelopes); err != nil {
		writeError(writer, http.StatusServiceUnavailable, requestID, "reporting_unavailable", "reporting hand-off was not accepted")
		return
	}
	writer.Header().Set("X-Paperboat-Protocol", ProtocolV1)
	writer.WriteHeader(http.StatusNoContent)
}

func writeDiagnosticJSON(writer http.ResponseWriter, requestID string, value any) {
	encoded, err := json.Marshal(value)
	if err != nil || len(encoded) > maxJSONBytes {
		writeError(writer, http.StatusServiceUnavailable, requestID, "diagnostics_unavailable", "diagnostic response is unavailable")
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("X-Paperboat-Protocol", ProtocolV1)
	_, _ = writer.Write(append(encoded, '\n'))
}

// bugreportTimeout bounds creating a bundle: it reads up to the whole disk event ring (50 MB), zips and verifies it, which
// the generic local API timeout (5 s) did not cover on a loaded host (F21-164: fts-t wrote the 1 MB bundle after the
// command had already failed "create local bundle" on deadline_exceeded).
const bugreportTimeout = time.Minute
