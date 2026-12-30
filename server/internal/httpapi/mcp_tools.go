package httpapi

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
)

// How a hosted tool (shared/mcpcatalog) reaches the API: by replaying the API's own routes in-process as the caller.
// There is no progress reporting: the endpoint is stateless with JSON responses, and a hosted call is a few API round
// trips at most.

// mcpReplayMaxBytes bounds one replayed response; the largest is a 200-item list page.
const mcpReplayMaxBytes = 8 << 20

// mcpReplayMaxBody bounds one replayed request body; the largest is a tunnel route with its rules.
const mcpReplayMaxBody = 256 << 10

// mcpReplayRefused are the routes no tool may replay: the agent's own consent, and the MCP endpoint.
// Their handlers refuse an MCP principal too; this keeps a tool bug from ever reaching them.
var mcpReplayRefused = []string{mcpPath, "/v1/mcp-clients", "/v1/mcp-tool-calls", "/v1/auth/", "/v1/api-tokens"}

// mcpReplayRefusedSegment is a path segment no tool may reach under any prefix (the API tokens of a workspace live at
// /v1/workspaces/{id}/api-tokens).
const mcpReplayRefusedSegment = "api-tokens"

// mcpReplay is mcpcatalog.API for a hosted call: it serves a tool's requests in-process on routes as the MCP caller p, so
// the routes' own authorization (requireScope against p's scopes, workspace membership, team SSO) applies unchanged. With
// an API token (bearer), routes are mcpTokenRoutes, which authenticate it again and set the principal themselves.
func mcpReplay(routes http.Handler, p principal, bearer string) mcpcatalog.API {
	return func(ctx context.Context, workspace string, call mcpcatalog.Request) (mcpcatalog.Answer, error) {
		switch call.Method {
		case http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete:
		default:
			return mcpcatalog.Answer{}, fmt.Errorf("hosted MCP tools cannot send %s", call.Method)
		}
		target, err := url.Parse(call.Path)
		if err != nil || target.IsAbs() || target.Host != "" || target.RawQuery != "" || target.Fragment != "" || !strings.HasPrefix(target.Path, "/v1/") || path.Clean(target.Path) != target.Path ||
			slices.Contains(strings.Split(target.Path, "/"), mcpReplayRefusedSegment) ||
			slices.ContainsFunc(mcpReplayRefused, func(prefix string) bool {
				return target.Path == prefix || strings.HasPrefix(target.Path, strings.TrimSuffix(prefix, "/")+"/")
			}) {
			return mcpcatalog.Answer{}, fmt.Errorf("hosted MCP tool asked for an invalid route %q", call.Path)
		}
		address := call.Path
		if len(call.Query) > 0 {
			address += "?" + call.Query.Encode()
		}
		if address, err = clientapi.WorkspaceRequestPath(workspace, address); err != nil {
			return mcpcatalog.Answer{}, err
		}
		var body io.Reader = http.NoBody
		if call.Body != nil {
			raw, err := json.Marshal(call.Body)
			if err != nil {
				return mcpcatalog.Answer{}, fmt.Errorf("encode the request to %s: %w", target.Path, err)
			}
			if len(raw) > mcpReplayMaxBody {
				return mcpcatalog.Answer{}, errors.New("the request is too large")
			}
			body = bytes.NewReader(raw)
		}
		if p.MCPGrant != nil {
			ctx = db.WithCredential(ctx, p.User.ID, p.MCPGrant.ConsentID)
		}
		req, err := http.NewRequestWithContext(context.WithValue(ctx, authContextKey{}, p), call.Method, address, body)
		if err != nil {
			return mcpcatalog.Answer{}, err
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if call.Body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if call.IfMatch != "" {
			req.Header.Set("If-Match", call.IfMatch)
		}
		if call.IdempotencyKey != "" {
			req.Header.Set("Idempotency-Key", call.IdempotencyKey)
		}
		rec := &mcpReplayRecorder{header: http.Header{}}
		routes.ServeHTTP(rec, req)
		if rec.overflow {
			return mcpcatalog.Answer{}, errors.New("the answer is too large; narrow the request")
		}
		status := cmp.Or(rec.status, http.StatusOK)
		var envelope struct {
			Data  json.RawMessage `json:"data"`
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
				Details struct {
					Errors any `json:"errors"`
				} `json:"details"`
			} `json:"error"`
		}
		if status < 200 || status > 299 {
			if json.Unmarshal(rec.body.Bytes(), &envelope) != nil || envelope.Error.Code == "" {
				return mcpcatalog.Answer{}, &mcpcatalog.Error{Status: status}
			}
			return mcpcatalog.Answer{}, &mcpcatalog.Error{Status: status, Code: envelope.Error.Code, Message: envelope.Error.Message, Problems: envelope.Error.Details.Errors}
		}
		answer := mcpcatalog.Answer{ETag: rec.header.Get("ETag")}
		if status == http.StatusNoContent || rec.body.Len() == 0 {
			return answer, nil
		}
		if err := json.Unmarshal(rec.body.Bytes(), &envelope); err != nil {
			return mcpcatalog.Answer{}, fmt.Errorf("read the answer of %s: %w", target.Path, err)
		}
		answer.Data = envelope.Data
		return answer, nil
	}
}

type mcpReplayRecorder struct {
	header   http.Header
	status   int
	body     bytes.Buffer
	overflow bool
}

func (r *mcpReplayRecorder) Header() http.Header { return r.header }

func (r *mcpReplayRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}

func (r *mcpReplayRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if r.body.Len()+len(p) > mcpReplayMaxBytes {
		r.overflow = true
		return 0, errors.New("response too large")
	}
	return r.body.Write(p)
}

// mcpOrElse opens one console-only route to a hosted MCP call that holds scope. Such a principal exists only inside a
// replay (mcpReplay): the person signed the agent in and allowed it the toolset.
func mcpOrElse(scope string, next, others http.Handler) http.Handler {
	scoped := requireScope(scope, next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := principalFromContext(r.Context()); ok && p.MCP && p.Client != nil {
			scoped.ServeHTTP(w, r)
			return
		}
		others.ServeHTTP(w, r)
	})
}
