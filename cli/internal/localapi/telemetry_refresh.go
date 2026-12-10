package localapi

import (
	"context"
	"io"
	"net/http"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

// refreshTelemetry makes the daemon re-read the telemetry choice `pb config set telemetry` just saved. The request
// carries nothing: the daemon reads its own config, so a caller cannot make it report or stop reporting on its say-so.
func (s *Server) refreshTelemetry(w http.ResponseWriter, r *http.Request, requestID string, peer Peer) {
	if !s.ownsPeer(peer) && !peerIsRoot(peer) { // root: sudo pb config set telemetry
		writeError(w, http.StatusForbidden, requestID, "permission_denied", "telemetry refresh is for this account and the Paperboat service")
		return
	}
	if r.Method != http.MethodPost || r.URL.RawQuery != "" || r.ContentLength != 0 || r.Header.Get("Content-Type") != "" {
		writeError(w, http.StatusBadRequest, requestID, "invalid_request", "telemetry refresh requires an empty POST")
		return
	}
	errorreport.Current().ApplyChoice()
	w.Header().Set("X-Paperboat-Protocol", ProtocolV1)
	w.WriteHeader(http.StatusNoContent)
}

// RefreshTelemetry tells the running daemon to apply the saved telemetry choice now.
func (c *Client) RefreshTelemetry(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://paperboat.local/v1/telemetry/refresh", nil)
	if err != nil {
		return err
	}
	request.Header.Set("X-Paperboat-Request-ID", localRequestID())
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.Header.Get("X-Paperboat-Protocol") != ProtocolV1 {
		return ErrVersionMismatch
	}
	if response.StatusCode != http.StatusNoContent {
		return decodeRemoteErrorReader(response.StatusCode, io.LimitReader(response.Body, maxJSONBytes+1))
	}
	return nil
}
