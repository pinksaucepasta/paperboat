package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/clientreport"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"

	"github.com/pinksaucepasta/paperboat/server/internal/canonicaljson"
	"github.com/pinksaucepasta/paperboat/server/internal/nodeauth"
)

type scopedRelayObservationNodeKey struct{}

func (s *EdgeService) SetNodeCredentials(resolver nodeauth.Resolver) { s.nodeCredentials = resolver }

// Scoped runtime credentials cannot call operations without an exact node
// binding. Account pairing and operator administration have separate handlers.
func (s *EdgeService) authorizeNodeRequest(r *http.Request) (bool, error) {
	if nodeauth.Managed(r, s.credential) {
		// The shared credential names no node: every node read or write, certificate distribution
		// included, needs the node's own bound credential.
		return false, nil
	}
	if s.nodeCredentials == nil || nodeauth.Bearer(r) == "" {
		return false, nil
	}
	node, err := s.nodeCredentials.RuntimeNode(r.Context(), nodeauth.Bearer(r))
	if err != nil {
		if nodeauth.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	if node == "" {
		return false, nil
	}
	if r.Method == http.MethodGet && (r.URL.Path == "/v1/trust/revocations" || r.URL.Path == "/v1/trust/jwks") {
		return true, nil
	}
	if r.Method == http.MethodGet && r.URL.Path == "/v1/edge/browser-terminal/control" {
		return r.Header.Get("X-Paperboat-Edge-Node-ID") == node && r.Header.Get("X-Paperboat-Edge-Process-Epoch") != "", nil
	}
	if strings.HasPrefix(r.URL.Path, "/v1/edge/certificates/distributions/") {
		// The distribution hub binds the queue to this credential's node itself.
		return true, nil
	}
	if r.Method == http.MethodPost && (r.URL.Path == clientreport.NodePath || r.URL.Path == clientreport.NodeLinesPath) {
		// What it sends names no node: it is always the credential's own.
		*r = *r.WithContext(context.WithValue(r.Context(), reportingNodeKey{}, node))
		return true, nil
	}
	if r.Method == http.MethodPost && r.URL.Path == "/v1/relay/nodes/observe" {
		// The observation handler checks the decoded node against this credential binding.
		*r = *r.WithContext(context.WithValue(r.Context(), scopedRelayObservationNodeKey{}, node))
		return true, nil
	}
	switch r.URL.Path {
	case "/v1/relay/nodes/start", "/v1/nodes/register", "/v1/nodes/heartbeat", "/v1/edge/routes/desired-state", "/v1/edge/ingress/desired-state", "/v1/edge/inspector/access", "/v1/edge/routes/observations", "/v1/edge/usage-reports", nodemesh.PeersPath:
	default:
		return false, nil
	}
	if r.Method != http.MethodPost || r.Body == nil {
		return false, nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxEdgeDocument+1))
	closeErr := r.Body.Close()
	if err != nil || closeErr != nil {
		return false, errors.Join(err, closeErr)
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	if len(raw) > maxEdgeDocument || canonicaljson.RejectDuplicateFields(raw) != nil {
		return false, nil
	}
	var in struct {
		NodeID     string `json:"node_id"`
		EdgeNodeID string `json:"edge_node_id"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return false, nil
	}
	if in.NodeID != "" && in.NodeID != node || in.EdgeNodeID != "" && in.EdgeNodeID != node {
		return false, nil
	}
	return in.NodeID == node || in.EdgeNodeID == node, nil
}

// warnNodeRefusal names who sent a refused node request: the path, the peer, the forwarded
// chain and the node id the body claims, so an unknown caller can be found and stopped.
func warnNodeRefusal(r *http.Request) {
	var claimed struct {
		NodeID     string `json:"node_id"`
		EdgeNodeID string `json:"edge_node_id"`
	}
	if r.Body != nil {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, maxEdgeDocument))
		_ = json.Unmarshal(raw, &claimed)
	}
	node := claimed.NodeID
	if node == "" {
		node = claimed.EdgeNodeID
	}
	slog.WarnContext(r.Context(), "node request refused", "path", r.URL.Path, "remote_addr", r.RemoteAddr,
		//paperboat:allow-source-policy proxy-header owner=server-controlplane reason=refusal-log-only-no-auth
		"forwarded_for", r.Header.Get("X-Forwarded-For"), "claimed_node_id", node,
		"bearer_present", nodeauth.Bearer(r) != "", "user_agent", r.UserAgent())
}
