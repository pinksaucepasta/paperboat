package httpapi

import (
	"net"
	"net/http"
	"strconv"
	"strings"

	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/server/internal/telemetry"
)

// telemetryDiagnosticsPath is intentionally outside the public /v1 API. The
// endpoint is a literal-loopback operator surface and is never authenticated
// by a browser or a remote proxy.
const telemetryDiagnosticsPath = "/diagnostics"

func telemetryDiagnostics(source *telemetry.Diagnostics) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		// Diagnostics can contain current operational state. Never let an
		// intermediary cache either a successful snapshot or an error that
		// could disclose endpoint availability.
		writer.Header().Set("Content-Type", "application/json")
		writer.Header().Set("Cache-Control", "no-store")
		writer.Header().Set("X-Content-Type-Options", "nosniff")
		if !localCaller(request) {
			writeDiagnosticsError(writer, request, http.StatusForbidden, "forbidden", "Diagnostics are available only from localhost.")
			return
		}
		if request.Method != http.MethodGet {
			writer.Header().Set("Allow", http.MethodGet)
			writeDiagnosticsError(writer, request, http.StatusMethodNotAllowed, "method_not_allowed", "Diagnostics support GET only.")
			return
		}
		if request.URL == nil || request.URL.Path != telemetryDiagnosticsPath || request.URL.RawQuery != "" || request.URL.Fragment != "" || request.ContentLength > 0 || len(request.TransferEncoding) != 0 {
			writeDiagnosticsError(writer, request, http.StatusNotFound, "not_found", "The requested endpoint was not found.")
			return
		}
		if source == nil {
			writeDiagnosticUnavailable(writer, request)
			return
		}
		requestID := requestIDFromContext(request.Context())
		correlationID := serverdiagnostics.CorrelationID(request.Context())
		body, err := source.JSONWithIdentity(requestID, correlationID)
		if err != nil {
			writeDiagnosticUnavailable(writer, request, err)
			return
		}
		if len(body) > telemetry.MaximumDiagnosticsBytes || len(body) > 16<<20 {
			writeDiagnosticUnavailable(writer, request)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		writer.Header().Set("Cache-Control", "no-store")
		writer.Header().Set("X-Content-Type-Options", "nosniff")
		writer.Header().Set("Content-Length", strconv.Itoa(len(body)))
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write(body)
	})
}

func writeDiagnosticUnavailable(writer http.ResponseWriter, request *http.Request, causes ...error) {
	writeDiagnosticsError(writer, request, http.StatusServiceUnavailable, "diagnostics_unavailable", "Diagnostics are temporarily unavailable.", causes...)
}

func writeDiagnosticsError(writer http.ResponseWriter, request *http.Request, status int, code, message string, causes ...error) {
	if request == nil {
		request = &http.Request{}
	}
	writeError(writer, request, status, code, message, causes...)
}

// localCaller reports whether a program on this host asked this server itself. A proxy on the same host also connects
// from loopback, so a request that names another host or carries a forwarding header came from outside.
func localCaller(request *http.Request) bool {
	if request == nil || !loopbackHost(request.RemoteAddr) || !loopbackHost(request.Host) {
		return false
	}
	forwarded, _ := request.Context().Value(forwardedContextKey{}).(bool)
	return !forwarded
}

func loopbackHost(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return host == "localhost" || ip != nil && ip.IsLoopback()
}
