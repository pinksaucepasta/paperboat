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
	"sort"
	"strings"
	"unicode"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/clientcaps"
)

// The hosted MCP tools. Each takes the same arguments as the pb command of the same name (shared/mcpcatalog) and
// does what that command does against the API, by replaying the API's own routes in-process as the caller, so the
// routes' authorization, workspace checks and response shapes apply unchanged.

// hostedMCPTool is one hosted tool: the input properties it reads (exactly the catalog's, checked by
// TestHostedMCPToolsMatchTheCatalog) and its implementation.
type hostedMCPTool struct {
	properties []string
	run        func(ctx context.Context, api mcpAPI, args map[string]any) (any, error)
}

// maxMCPTags bounds one call's tag filter, which is matched against up to clientcaps ListAll machines.
const maxMCPTags = 32

var mcpInventoryFilters = []string{"q", "state", "owner"}

var hostedMCPTools = map[string]hostedMCPTool{
	"machine_list": {properties: append([]string{"workspace", "tag", "limit", "all"}, mcpInventoryFilters...), run: mcpMachineList},
	"preview_list": {properties: append([]string{"workspace", "cursor", "limit", "all"}, mcpInventoryFilters...), run: mcpPreviewList},
	"tunnel_list":  {properties: append([]string{"workspace", "cursor", "limit", "all", "ephemeral"}, mcpInventoryFilters...), run: mcpTunnelList},
	"team_list":    {properties: []string{"workspace"}, run: mcpTeamList},
	"team_get":     {properties: []string{"workspace", "team"}, run: mcpTeamGet},
}

// mcpMachineList is `pb machine list` (cli/cmd/pb/machine_commands.go machineListCommand): the server filters by
// the first tag, further tags narrow the set read up to the all bound.
func mcpMachineList(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	caps := clientcaps.Merge(limits.Client())
	maxItems, err := mcpListBound(args)
	if err != nil {
		return nil, err
	}
	query := mcpInventoryQuery(args)
	query.Set("sort", "alias")
	tags := argStrings(args, "tag")
	if len(tags) > maxMCPTags {
		return nil, fmt.Errorf("give at most %d tags", maxMCPTags)
	}
	for i, tag := range tags {
		tags[i] = "tag:" + strings.TrimPrefix(tag, "tag:")
	}
	read := maxItems
	if len(tags) > 0 {
		query.Set("tag", strings.TrimPrefix(tags[0], "tag:"))
	}
	if len(tags) > 1 {
		read = caps.ListAll
	}
	machines, total, err := clientapi.CollectKeysetPage[map[string]any](ctx, api.Request, "/v1/machines", query, read)
	if err != nil {
		return nil, err
	}
	if len(tags) > 1 {
		machines = slices.DeleteFunc(machines, func(machine map[string]any) bool {
			have, _ := machine["tags"].([]any)
			return slices.ContainsFunc(tags, func(tag string) bool { return !slices.Contains(have, any(tag)) })
		})
		total = len(machines)
		machines = machines[:min(len(machines), maxItems)]
	}
	return map[string]any{"version": "1", "machines": machines, "total": total}, nil
}

// mcpPreviewList is `pb preview list` (cli/cmd/pb/preview_command.go runPreviewListCobra): one page, active previews
// unless all or a state is given.
func mcpPreviewList(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	query, err := mcpPageQuery(args)
	if err != nil {
		return nil, err
	}
	if !argBool(args, "all") && query.Get("state") == "" {
		query.Set("state", "active")
	}
	var page json.RawMessage
	err = api.Do(ctx, http.MethodGet, "/v1/previews?"+query.Encode(), nil, &page)
	return page, err
}

// mcpTunnelList is `pb tunnel list` (cli/cmd/pb/tunnel_list_state.go tunnelListCommand); with ephemeral it lists
// previews instead, as the command does.
func mcpTunnelList(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	if argBool(args, "ephemeral") {
		return mcpPreviewList(ctx, api, args)
	}
	query, err := mcpPageQuery(args)
	if err != nil {
		return nil, err
	}
	var page json.RawMessage
	err = api.Do(ctx, http.MethodGet, "/v1/tunnels?"+query.Encode(), nil, &page)
	return page, err
}

// mcpTeamList is `pb team list` (cli/cmd/pb/team_command.go teamReadCommand): every team, by team ID.
func mcpTeamList(ctx context.Context, api mcpAPI, _ map[string]any) (any, error) {
	var teams []map[string]any
	if err := api.Do(ctx, http.MethodGet, "/v1/teams", nil, &teams); err != nil {
		return nil, err
	}
	sort.SliceStable(teams, func(i, j int) bool { return fmt.Sprint(teams[i]["team_id"]) < fmt.Sprint(teams[j]["team_id"]) })
	return teams, nil
}

// mcpTeamGet is `pb team get <team>` (cli/internal/api/teams.go GetTeamDetails): the team with its member, grant
// and machine rows.
func mcpTeamGet(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	id := argString(args, "team")
	if !validTeamIdentifier(id) {
		return nil, errors.New("team must be a valid identifier")
	}
	var team map[string]any
	if err := api.Do(ctx, http.MethodGet, "/v1/teams/"+url.PathEscape(id), nil, &team); err != nil {
		return nil, err
	}
	for _, list := range []string{"members", "grants", "machines"} {
		rows, err := clientapi.CollectCursorInventory[json.RawMessage](ctx, api.Request, "/v1/teams/"+url.PathEscape(id)+"/"+list)
		if err != nil {
			return nil, err
		}
		team[list] = rows
	}
	return team, nil
}

// validTeamIdentifier is the CLI's check (cli/cmd/pb/team_command.go validTeamCLIIdentifier); it also keeps a path
// separator out of the replayed route.
func validTeamIdentifier(s string) bool {
	if len(s) == 0 || len(s) > 256 {
		return false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-' && r != '.' && r != ':' {
			return false
		}
	}
	return true
}

func mcpInventoryQuery(args map[string]any) url.Values {
	query := url.Values{}
	for _, key := range mcpInventoryFilters {
		if value := argString(args, key); value != "" {
			query.Set(key, value)
		}
	}
	return query
}

// mcpPageQuery is the tunnel and preview list paging (cli/cmd/pb/tunnel_command.go tunnelPageFlags).
func mcpPageQuery(args map[string]any) (url.Values, error) {
	limit := argInt(args, "limit", 100)
	if limit < 1 || limit > 200 {
		return nil, errors.New("limit must be between 1 and 200")
	}
	cursor := argString(args, "cursor")
	if len(cursor) > 4096 || strings.ContainsAny(cursor, "\x00\r\n") {
		return nil, errors.New("cursor is invalid")
	}
	query := mcpInventoryQuery(args)
	query.Set("limit", fmt.Sprint(limit))
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	return query, nil
}

// Arguments have passed the tool's input schema, so each has its declared type when present.
func argString(args map[string]any, name string) string {
	value, _ := args[name].(string)
	return strings.TrimSpace(value)
}

func argBool(args map[string]any, name string) bool {
	value, _ := args[name].(bool)
	return value
}

func argInt(args map[string]any, name string, fallback int) int {
	if value, ok := args[name].(float64); ok {
		return int(value)
	}
	return fallback
}

func argStrings(args map[string]any, name string) []string {
	values, _ := args[name].([]any)
	out := make([]string, 0, len(values))
	for _, value := range values {
		if s, ok := value.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// mcpReplayMaxBytes bounds one replayed response; the largest is a 200-item list page.
const mcpReplayMaxBytes = 8 << 20

// mcpReplayMaxBody bounds one replayed request body; the largest is a tunnel route with its rules.
const mcpReplayMaxBody = 256 << 10

// mcpAPI is what a hosted tool may ask of the API, as the MCP caller: reads through Request (the shared clientapi
// helpers) and every method through Call. There is no progress reporting: the endpoint is stateless with JSON
// responses, and the SDK delivers a notification only on a stream the stateless transport does not have (a hosted
// call is one API round trip, a few at most, so there is nothing long to report).
type mcpAPI struct {
	clientapi.Request
	Call func(ctx context.Context, call mcpCall) (mcpAnswer, error)
}

// mcpCall is one replayed request, with the headers the pb command sends on writes.
type mcpCall struct {
	Method, Path            string
	Body                    any
	IfMatch, IdempotencyKey string
}

// mcpAnswer is a 2xx answer: the envelope's data and the ETag header.
type mcpAnswer struct {
	Status int
	ETag   string
	Data   json.RawMessage
}

// mcpAPIError is a non-2xx answer, typed so tools branch on the code (a generation conflict is retried, as pb does).
type mcpAPIError struct {
	Status        int
	Code, Message string
}

func (e *mcpAPIError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("Paperboat answered HTTP %d", e.Status)
	}
	return fmt.Sprintf("%s (%s)", e.Message, e.Code)
}

// mcpReplayRefused are the routes no tool may replay: the agent's own consent and approvals, and the MCP endpoint.
// Their handlers refuse an MCP principal too; this keeps a tool bug from ever reaching them.
var mcpReplayRefused = []string{mcpPath, "/v1/mcp-clients", "/v1/mcp-approvals", "/v1/mcp-tool-calls", "/v1/auth/", "/v1/api-tokens"}

// mcpReplayRefusedSegment is a path segment no tool may reach under any prefix (the API tokens of a workspace live at
// /v1/workspaces/{id}/api-tokens).
const mcpReplayRefusedSegment = "api-tokens"

// mcpReplay serves a tool's API requests in-process on routes as the MCP caller p, in the selected workspace, so
// the routes' own authorization (requireScope against p's scopes, workspace checks) applies unchanged.
func mcpReplay(routes http.Handler, p principal, workspace string) mcpAPI {
	var api mcpAPI
	api.Call = func(ctx context.Context, call mcpCall) (mcpAnswer, error) {
		return mcpServe(ctx, routes, p, workspace, call)
	}
	api.Request = clientapi.Request{
		InvalidResponse: func(err error) error { return err },
		Do: func(ctx context.Context, method, path string, body, out any) error {
			answer, err := api.Call(ctx, mcpCall{Method: method, Path: path, Body: body})
			if err != nil || out == nil {
				return err
			}
			return json.Unmarshal(answer.Data, out)
		},
	}
	return api
}

func mcpServe(ctx context.Context, routes http.Handler, p principal, workspace string, call mcpCall) (mcpAnswer, error) {
	switch call.Method {
	case http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete:
	default:
		return mcpAnswer{}, fmt.Errorf("hosted MCP tools cannot send %s", call.Method)
	}
	target, err := url.Parse(call.Path)
	if err != nil || target.IsAbs() || target.Host != "" || !strings.HasPrefix(target.Path, "/v1/") || path.Clean(target.Path) != target.Path ||
		slices.Contains(strings.Split(target.Path, "/"), mcpReplayRefusedSegment) ||
		slices.ContainsFunc(mcpReplayRefused, func(prefix string) bool {
			return target.Path == prefix || strings.HasPrefix(target.Path, strings.TrimSuffix(prefix, "/")+"/")
		}) {
		return mcpAnswer{}, fmt.Errorf("hosted MCP tool asked for an invalid route %q", call.Path)
	}
	if workspace != "" {
		query := target.Query()
		query.Set("workspace", workspace)
		target.RawQuery = query.Encode()
	}
	var body io.Reader = http.NoBody
	if call.Body != nil {
		raw, err := json.Marshal(call.Body)
		if err != nil {
			return mcpAnswer{}, fmt.Errorf("encode the request to %s: %w", target.Path, err)
		}
		if len(raw) > mcpReplayMaxBody {
			return mcpAnswer{}, errors.New("the request is too large")
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(context.WithValue(ctx, authContextKey{}, p), call.Method, target.String(), body)
	if err != nil {
		return mcpAnswer{}, err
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
		return mcpAnswer{}, errors.New("the answer is too large; narrow the request")
	}
	status := cmp.Or(rec.status, http.StatusOK)
	if status < 200 || status > 299 {
		var envelope ErrorResponse
		if json.Unmarshal(rec.body.Bytes(), &envelope) != nil || envelope.Error.Code == "" {
			return mcpAnswer{}, &mcpAPIError{Status: status, Message: string(bytes.TrimSpace(rec.body.Bytes()))}
		}
		return mcpAnswer{}, &mcpAPIError{Status: status, Code: envelope.Error.Code, Message: envelope.Error.Message}
	}
	answer := mcpAnswer{Status: status, ETag: rec.header.Get("ETag")}
	if status == http.StatusNoContent || rec.body.Len() == 0 {
		return answer, nil
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rec.body.Bytes(), &envelope); err != nil {
		return mcpAnswer{}, fmt.Errorf("read the answer of %s: %w", target.Path, err)
	}
	answer.Data = envelope.Data
	return answer, nil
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

func marshalMCPResult(out any) (string, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(out); err != nil {
		return "", fmt.Errorf("encode the MCP tool result: %w", err)
	}
	return strings.TrimSpace(buf.String()), nil
}
