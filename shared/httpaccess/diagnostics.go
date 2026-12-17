package httpaccess

import "bytes"

// Lines net/http and x/net/http2 write to a server's ErrorLog for what one remote peer sent (scanners, port probes,
// aborted handshakes, protocol errors; Go 1.27 net/http/server.go, x/net http2/server.go). Prior art: Caddy and
// Tailscale's derper (types/logger.HTTPServerLogFilter) drop them from the server error log.
var clientCausedDiagnostics = [][]byte{
	[]byte("http: TLS handshake error"),
	[]byte("http2: server: error reading preface"),
	[]byte("http2: server connection error from"),
	[]byte("http2: server closing client connection"),
	[]byte("timeout waiting for SETTINGS frames"),
	[]byte("timeout waiting for PING response"),
}

// ClientCausedDiagnostic reports whether an HTTP server log line is about one peer's connection.
func ClientCausedDiagnostic(line []byte) bool {
	for _, prefix := range clientCausedDiagnostics {
		if bytes.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

// ServerLogFilter is an http.Server ErrorLog writer (log.New(ServerLogFilter(log.Printf), "", 0)) that drops what one
// peer caused and hands every other line to the function.
type ServerLogFilter func(format string, args ...any)

func (f ServerLogFilter) Write(line []byte) (int, error) {
	if !ClientCausedDiagnostic(line) {
		f("%s", line)
	}
	return len(line), nil
}
