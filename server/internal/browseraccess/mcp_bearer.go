package browseraccess

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
)

// MCPOAuth, when set, lets cloud agents reach a published MCP server's HTTPS address with an OAuth access token from
// the hosted MCP endpoint's authorization server (WorkOS AuthKit; mcpauth checks the token and the authorization, so
// revoking an agent's authorization ends both). This path terminates TLS at the edge like a browser preview; the
// peer-network path (pb mcp connect) is the end-to-end encrypted one.
type MCPOAuth struct {
	Verifier   *mcpauth.Verifier
	Authorizer *mcpauth.Authorizer
	// Limiter bounds requests per WorkOS user (the hosted endpoint's MCP call rate).
	Limiter *ratelimit.Limiter
}

const (
	// mcpCredentialPrefix marks the stored copy of an MCP OAuth token (authorizeMachine never renews it).
	mcpCredentialPrefix = "mcpcredential"
	// mcpCredentialLifetime bounds how long an open stream (an SSE stream, a long tool call) lives, and so how long
	// it outlives a revoked or expired OAuth token; every new request re-checks the token and its authorization.
	mcpCredentialLifetime = 5 * time.Minute
)

// mcpResource is a published MCP server's canonical address, the audience its tokens must name (RFC 8707).
func mcpResource(host, path string) string {
	return "https://" + host + strings.TrimSuffix(path, "/")
}

// MCPMetadata is what the edge needs to serve an MCP server's protected resource metadata (RFC 9728) and challenge
// unauthenticated agents: the authorization server, the server's path and its canonical address (the resource).
type MCPMetadata struct {
	AuthorizationServer string `json:"authorization_server"`
	Path                string `json:"path"`
	Resource            string `json:"resource"`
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
	out := MCPMetadata{AuthorizationServer: s.mcpOAuth.Verifier.Issuer()}
	err = s.db.Pool().QueryRow(ctx, `SELECT s.path FROM paperboat.mcp_servers s JOIN paperboat.tunnels t ON t.id=s.tunnel_id
WHERE t.stable_endpoint=$1 AND t.desired_state='active' AND t.deleted_at IS NULL`, "https://"+host).Scan(&out.Path)
	if errors.Is(err, pgx.ErrNoRows) {
		return MCPMetadata{}, ErrNotAuthorized
	}
	out.Resource = mcpResource(host, out.Path)
	return out, err
}

// AuthorizeMCPBearer admits an agent's OAuth access token for one MCP server's route. The token must be signed by
// the configured issuer for exactly this server (audience https://host+path), its authorization must be live
// (mcpauth.Authorizer: an active account, not revoked, not too old), and that account must be allowed the tunnel as
// for a private tunnel (owner, team grant, viewer policy). It is then held as a machine credential bound to this host
// and route for at most its own lifetime and five minutes, never renewed: the edge's lease polls and the publishing
// machine's re-checks revalidate access, and an open stream ends at the latest when that copy runs out.
// A bad token is ErrExpired (the edge answers 401 with the OAuth challenge); a valid token without access is
// ErrAccessDenied.
func (s *Service) AuthorizeMCPBearer(ctx context.Context, token, host, kind, id, route string) (Authorization, error) {
	if s.mcpOAuth == nil || s.mcpOAuth.Verifier == nil || s.mcpOAuth.Authorizer == nil || kind != "tunnel" || id == "" {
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
	claims, err := s.mcpOAuth.Verifier.VerifyFor(ctx, token, mcpResource(host, path))
	if errors.Is(err, mcpauth.ErrInvalidToken) {
		return Authorization{}, ErrExpired
	}
	if err != nil {
		return Authorization{}, err
	}
	if s.mcpOAuth.Limiter != nil {
		if ok, _ := s.mcpOAuth.Limiter.Allow("mcp-gateway:" + claims.Subject); !ok {
			return Authorization{}, ErrCapacity
		}
	}
	user, err := s.mcpOAuth.Authorizer.Authorize(ctx, claims)
	switch {
	case errors.Is(err, mcpauth.ErrNoAccount):
		return Authorization{}, ErrAccessDenied
	case errors.Is(err, mcpauth.ErrAuthorizationEnded), errors.Is(err, mcpauth.ErrInvalidToken):
		return Authorization{}, ErrExpired
	case err != nil:
		return Authorization{}, err
	}
	account := user.ID
	expires := claims.Expiry
	// The token is stored once (its hash) and reused until it runs out; an expired copy is replaced.
	h := digest(token)
	var stored bool
	var issueErr error
	if err = s.db.Pool().QueryRow(ctx, `WITH gone AS (DELETE FROM paperboat.browser_machine_credentials WHERE token_hash=$1 AND revoked_at IS NULL AND expires_at<=$2)
SELECT EXISTS(SELECT 1 FROM paperboat.browser_machine_credentials WHERE token_hash=$1 AND expires_at>$2)`, h[:], s.now()).Scan(&stored); err != nil {
		return Authorization{}, err
	}
	if !stored {
		ttl := min(expires.Sub(s.now()), mcpCredentialLifetime)
		if ttl <= 0 {
			return Authorization{}, ErrExpired
		}
		// A concurrent request may store the same token first (token_hash is unique); the authorize below uses it.
		_, issueErr = s.issueMachineCredential(ctx, MachineCredentialRequest{AccountID: account, Host: host, ResourceKind: kind, ResourceID: id, RouteID: route, Action: "use", TTL: ttl}, token, mcpCredentialPrefix)
		if errors.Is(issueErr, ErrNotAuthorized) {
			return Authorization{}, ErrAccessDenied
		}
		if errors.Is(issueErr, ErrCapacity) || errors.Is(issueErr, ErrInvalid) {
			return Authorization{}, issueErr
		}
	}
	authorization, err := s.authorizeMachine(ctx, h[:], host, kind, id, route, "use", "token_hash=$1", false, true)
	if errors.Is(err, ErrNotAuthorized) {
		if issueErr != nil {
			return Authorization{}, issueErr // storing failed for another reason than a concurrent copy of the token
		}
		return Authorization{}, ErrAccessDenied
	}
	return authorization, err
}
