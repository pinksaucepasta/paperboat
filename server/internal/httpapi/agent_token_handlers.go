package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/agenttokens"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

// The token service for AI agents of a server with its own accounts (package agenttokens). Registration, tokens and
// revocation carry no cookie, so any page may call them (agents that run in a browser do); the decision is the person's, in
// the console, with their session.
func registerAgentTokens(mux *http.ServeMux, opts Options) {
	s := opts.AgentTokens
	issuer := config.NormalizeIssuer(opts.Config.HTTP.PublicBaseURL)
	public := func(pattern string, run http.HandlerFunc) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			noStore(w)
			run(w, r)
		})
	}
	metadata := func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"issuer": issuer, "authorization_endpoint": issuer + "/oauth2/authorize", "token_endpoint": issuer + "/oauth2/token",
			"registration_endpoint": issuer + "/oauth2/register", "revocation_endpoint": issuer + "/oauth2/revoke",
			"response_types_supported": []string{"code"}, "grant_types_supported": []string{"authorization_code", "refresh_token"},
			"code_challenge_methods_supported": []string{"S256"}, "token_endpoint_auth_methods_supported": []string{"none"},
			"revocation_endpoint_auth_methods_supported": []string{"none"}, "authorization_response_iss_parameter_supported": true,
		})
	}
	public("GET /.well-known/oauth-authorization-server", metadata)
	public("POST /oauth2/register", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Name      string   `json:"client_name"`
			Redirects []string `json:"redirect_uris"`
		}
		// Unknown fields are fine here: RFC 7591 clients send many.
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&in) != nil {
			writeOAuthError(w, r, &agenttokens.Error{Code: "invalid_client_metadata", Description: "send JSON"})
			return
		}
		id, err := s.Register(r.Context(), in.Name, in.Redirects)
		if err != nil {
			writeOAuthError(w, r, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"client_id": id, "client_name": in.Name, "redirect_uris": in.Redirects,
			"token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}})
	})
	mux.HandleFunc("GET /oauth2/authorize", func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		q := r.URL.Query()
		address, err := s.Authorize(r.Context(), agenttokens.Ask{ClientID: q.Get("client_id"), RedirectURI: q.Get("redirect_uri"), ResponseType: q.Get("response_type"), State: q.Get("state"),
			Challenge: q.Get("code_challenge"), ChallengeMethod: q.Get("code_challenge_method"), Resource: q.Get("resource")})
		if errors.Is(err, agenttokens.ErrUnknownClient) || errors.Is(err, agenttokens.ErrRedirect) {
			writeError(w, r, http.StatusBadRequest, "agent_unknown", "This agent, or the address it wants the answer at, is not registered here. Connect it again from the agent.")
			return
		}
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "sign_in_unavailable", "Connecting an agent is not available right now. Try again.", err)
			return
		}
		http.Redirect(w, r, address, http.StatusFound)
	})
	public("POST /oauth2/token", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if r.ParseForm() != nil {
			writeOAuthError(w, r, &agenttokens.Error{Code: "invalid_request", Description: "send a form"})
			return
		}
		form := r.PostForm.Get
		var out agenttokens.Tokens
		var err error
		switch form("grant_type") {
		case "authorization_code":
			out, err = s.Exchange(r.Context(), form("client_id"), form("code"), form("redirect_uri"), form("code_verifier"))
		case "refresh_token":
			out, err = s.Refresh(r.Context(), form("client_id"), form("refresh_token"))
		default:
			err = &agenttokens.Error{Code: "unsupported_grant_type", Description: "use authorization_code or refresh_token"}
		}
		if err != nil {
			writeOAuthError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
	public("POST /oauth2/revoke", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if r.ParseForm() != nil {
			writeOAuthError(w, r, &agenttokens.Error{Code: "invalid_request", Description: "send a form"})
			return
		}
		if err := s.Revoke(r.Context(), r.PostForm.Get("token")); err != nil {
			writeOAuthError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("GET /v1/auth/agent-requests/{request_id}", requireBrowserSession(opts.Auth, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out, err := s.Request(r.Context(), r.PathValue("request_id"))
		if err != nil {
			writeAgentRequestError(w, r, err)
			return
		}
		_ = data(w, out)
	})))
	for action, yes := range map[string]bool{"approve": true, "deny": false} {
		mux.Handle("POST /v1/auth/agent-requests/{request_id}/"+action, requireBrowserSession(opts.Auth, requireCSRF(opts.Auth, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, _ := principalFromContext(r.Context())
			var toolsets []string
			if yes {
				var ok bool
				if toolsets, ok = readWriteToolsets(w, r); !ok {
					return
				}
			}
			address, err := s.Decide(r.Context(), r.PathValue("request_id"), p.User.ID, yes, toolsets)
			if err != nil {
				writeAgentRequestError(w, r, err)
				return
			}
			_ = data(w, map[string]string{"url": address})
		}))))
	}
}

// agentTokenCORS lets a page of any site ask for tokens, as an agent that runs in a browser does. These addresses take no
// cookie, so the page gets nothing it did not bring.
func agentTokenCORS(next http.Handler) http.Handler {
	open := map[string]bool{"/.well-known/oauth-authorization-server": true, "/oauth2/register": true, "/oauth2/token": true, "/oauth2/revoke": true}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !open[r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}
		r.Header.Del("Origin") // answered here: the console's own rule, with cookies, does not apply
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, MCP-Protocol-Version")
		next.ServeHTTP(w, r)
	})
}

func writeAgentRequestError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, agenttokens.ErrRequest) {
		writeError(w, r, http.StatusNotFound, "agent_request_closed", "This request was answered or is too old. Connect again from the agent.")
		return
	}
	writeSignInError(w, r, err)
}

func writeOAuthError(w http.ResponseWriter, r *http.Request, err error) {
	var known *agenttokens.Error
	if !errors.As(err, &known) {
		logHTTPRejection(r, http.StatusServiceUnavailable, "temporarily_unavailable", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "temporarily_unavailable"})
		return
	}
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": known.Code, "error_description": known.Description})
}
