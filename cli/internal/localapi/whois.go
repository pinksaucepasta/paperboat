package localapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"net/url"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/appidentity"
)

// whois is GET /v1/whois?network=tcp&address=<ip:port>: who the open private connection from address to an app of this
// machine belongs to. The login user and root may ask, nobody else: the answer names a person. An empty answer means
// that no such connection is open.
func (s *Server) whois(writer http.ResponseWriter, request *http.Request, requestID string, peer Peer) {
	if !s.ownsPeer(peer) && !peerIsRoot(peer) {
		writeError(writer, http.StatusForbidden, requestID, "permission_denied", "whois is for this account and the Paperboat service")
		return
	}
	if request.Method != http.MethodGet {
		writer.Header().Set("Allow", http.MethodGet)
		writeError(writer, http.StatusMethodNotAllowed, requestID, "method_not_allowed", "whois method not allowed")
		return
	}
	query := request.URL.Query()
	network := query.Get("network")
	address, err := netip.ParseAddrPort(query.Get("address"))
	if err != nil || network != "tcp" && network != "udp" || request.ContentLength != 0 {
		writeError(writer, http.StatusBadRequest, requestID, "invalid_request", "whois request is invalid")
		return
	}
	if s.config.Whois == nil {
		writeError(writer, http.StatusServiceUnavailable, requestID, "unavailable", "whois is not available")
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), WorkerOpenSSHTimeout)
	defer cancel()
	who, err := s.config.Whois(ctx, network, address)
	if err != nil {
		writeError(writer, http.StatusServiceUnavailable, requestID, "unavailable", "the Paperboat service on this machine is not ready")
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("X-Paperboat-Protocol", ProtocolV1)
	_ = json.NewEncoder(writer).Encode(who)
}

// Whois asks this machine's service who the open private connection from address to an app belongs to. The zero visitor
// means that no such connection is open.
func (c *Client) Whois(ctx context.Context, network string, address netip.AddrPort) (appidentity.Visitor, error) {
	var who appidentity.Visitor
	err := c.getJSON(ctx, "/v1/whois?"+url.Values{"network": {network}, "address": {address.String()}}.Encode(), &who)
	return who, err
}
