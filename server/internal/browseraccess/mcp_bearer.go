package browseraccess

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpoauth"
)

// MCPOAuth, when set, lets cloud agents reach a published MCP server's HTTPS address with an OAuth access token from
// the configured authorization server (WorkOS AuthKit). This path terminates TLS at the edge like a browser preview;
// the peer-network path (pb mcp connect) is the end-to-end encrypted one.
type MCPOAuth struct {
	Verifier *mcpoauth.Verifier
}

// MCPMetadata is what the edge needs to serve an MCP server's protected resource metadata (RFC 9728) and challenge
// unauthenticated agents: the authorization server and the server's path.
type MCPMetadata struct {
	AuthorizationServer string `json:"authorization_server"`
	Path                string `json:"path"`
}

// SetMCPOAuth turns the HTTPS path to MCP servers on.
func (s *Service) SetMCPOAuth(oauth *MCPOAuth) { s.mcpOAuth = oauth }

// MCPServerMetadata answers for host when it is an active MCP server's address and the HTTPS path is on; otherwise
// ErrNotAuthorized (the edge then treats it as any private name).
func (s *Service) MCPServerMetadata(ctx context.Context, host string) (MCPMetadata, error) {
	host, err := validHost(host)
	if err != nil || s.mcpOAuth == nil || s.mcpOAuth.Verifier == nil {
		return MCPMetadata{}, ErrNotAuthorized
	}
	out := MCPMetadata{AuthorizationServer: s.mcpOAuth.Verifier.Issuer}
	err = s.db.Pool().QueryRow(ctx, `SELECT s.path FROM paperboat.mcp_servers s JOIN paperboat.tunnels t ON t.id=s.tunnel_id
WHERE t.stable_endpoint=$1 AND t.desired_state='active' AND t.deleted_at IS NULL`, "https://"+host).Scan(&out.Path)
	if errors.Is(err, pgx.ErrNoRows) {
		return MCPMetadata{}, ErrNotAuthorized
	}
	return out, err
}

// AuthorizeMCPBearer admits an agent's OAuth access token for one MCP server's route. The token must be signed by
// the configured issuer for exactly this server (audience https://host or https://host+path), name an active
// Paperboat user, and that user must be allowed the tunnel as for a private tunnel (owner, team grant, viewer
// policy). It is then held as a machine credential bound to this host and route for at most its own lifetime and five
// minutes, so the edge's lease polls and the publishing machine's re-checks revalidate it like any machine credential.
// A bad token is ErrExpired (the edge answers 401 with the OAuth challenge); a valid token without access is
// ErrAccessDenied.
func (s *Service) AuthorizeMCPBearer(ctx context.Context, token, host, kind, id, route string) (Authorization, error) {
	if s.mcpOAuth == nil || s.mcpOAuth.Verifier == nil || kind != "tunnel" || id == "" {
		return Authorization{}, ErrNotAuthorized
	}
	host, err := validHost(host)
	if err != nil {
		return Authorization{}, ErrInvalid
	}
	var path string
	err = s.db.Pool().QueryRow(ctx, `SELECT s.path FROM paperboat.mcp_servers s JOIN paperboat.tunnels t ON t.id=s.tunnel_id
WHERE t.id=$1 AND t.stable_endpoint=$2 AND t.desired_state='active' AND t.deleted_at IS NULL`, id, "https://"+host).Scan(&path)
	if errors.Is(err, pgx.ErrNoRows) {
		return Authorization{}, ErrNotAuthorized
	}
	if err != nil {
		return Authorization{}, err
	}
	claims, err := s.mcpOAuth.Verifier.Verify(ctx, token, "https://"+host, "https://"+host+path)
	if errors.Is(err, mcpoauth.ErrInvalidToken) {
		return Authorization{}, ErrExpired
	}
	if err != nil {
		return Authorization{}, err
	}
	var account string
	err = s.db.Pool().QueryRow(ctx, `SELECT id FROM paperboat.users WHERE workos_subject=$1 AND status='active'`, claims.Subject).Scan(&account)
	if errors.Is(err, pgx.ErrNoRows) {
		return Authorization{}, ErrAccessDenied
	}
	if err != nil {
		return Authorization{}, err
	}
	// The token is stored once (its hash) and reused until it runs out; an expired copy is replaced.
	h := digest(token)
	var stored bool
	if err = s.db.Pool().QueryRow(ctx, `WITH gone AS (DELETE FROM paperboat.browser_machine_credentials WHERE token_hash=$1 AND revoked_at IS NULL AND expires_at<=$2)
SELECT EXISTS(SELECT 1 FROM paperboat.browser_machine_credentials WHERE token_hash=$1 AND expires_at>$2)`, h[:], s.now()).Scan(&stored); err != nil {
		return Authorization{}, err
	}
	if !stored {
		ttl := min(claims.ExpiresAt.Sub(s.now()), 5*time.Minute)
		if ttl <= 0 {
			return Authorization{}, ErrExpired
		}
		// A concurrent request may store the same token first (token_hash is unique); the authorize below uses it.
		_, err = s.issueMachineCredential(ctx, MachineCredentialRequest{AccountID: account, Host: host, ResourceKind: kind, ResourceID: id, RouteID: route, Action: "use", TTL: ttl}, token)
		if errors.Is(err, ErrNotAuthorized) {
			return Authorization{}, ErrAccessDenied
		}
		if errors.Is(err, ErrCapacity) || errors.Is(err, ErrInvalid) {
			return Authorization{}, err
		}
	}
	authorization, err := s.AuthorizeMachineCredential(ctx, token, host, kind, id, route, "use")
	if errors.Is(err, ErrNotAuthorized) {
		return Authorization{}, ErrAccessDenied
	}
	return authorization, err
}
