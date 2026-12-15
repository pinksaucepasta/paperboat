package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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
	run        func(ctx context.Context, api clientapi.Request, args map[string]any) (any, error)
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
func mcpMachineList(ctx context.Context, api clientapi.Request, args map[string]any) (any, error) {
	caps := clientcaps.Merge(limits.Client())
	maxItems := argInt(args, "limit", caps.ListDefault)
	if argBool(args, "all") {
		maxItems = caps.ListAll
	} else if maxItems < 1 || maxItems > caps.ListMax {
		return nil, fmt.Errorf("limit must be between 1 and %d; use all for more", caps.ListMax)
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
	machines, total, err := clientapi.CollectKeysetPage[map[string]any](ctx, api, "/v1/machines", query, read)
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
func mcpPreviewList(ctx context.Context, api clientapi.Request, args map[string]any) (any, error) {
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
func mcpTunnelList(ctx context.Context, api clientapi.Request, args map[string]any) (any, error) {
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
func mcpTeamList(ctx context.Context, api clientapi.Request, _ map[string]any) (any, error) {
	var teams []map[string]any
	if err := api.Do(ctx, http.MethodGet, "/v1/teams", nil, &teams); err != nil {
		return nil, err
	}
	sort.SliceStable(teams, func(i, j int) bool { return fmt.Sprint(teams[i]["team_id"]) < fmt.Sprint(teams[j]["team_id"]) })
	return teams, nil
}

// mcpTeamGet is `pb team get <team>` (cli/internal/api/teams.go GetTeamDetails): the team with its member, grant
// and machine rows.
func mcpTeamGet(ctx context.Context, api clientapi.Request, args map[string]any) (any, error) {
	id := argString(args, "team")
	if !validTeamIdentifier(id) {
		return nil, errors.New("team must be a valid identifier")
	}
	var team map[string]any
	if err := api.Do(ctx, http.MethodGet, "/v1/teams/"+url.PathEscape(id), nil, &team); err != nil {
		return nil, err
	}
	for _, list := range []string{"members", "grants", "machines"} {
		rows, err := clientapi.CollectCursorInventory[json.RawMessage](ctx, api, "/v1/teams/"+url.PathEscape(id)+"/"+list)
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

// mcpReplay serves a tool's API reads in-process on routes as the MCP caller p, in the selected workspace. Only
// GET is replayed: hosted tools read.
func mcpReplay(routes http.Handler, p principal, workspace string) clientapi.Request {
	return clientapi.Request{
		InvalidResponse: func(err error) error { return err },
		Do: func(ctx context.Context, method, path string, body, out any) error {
			if method != http.MethodGet || body != nil {
				return errors.New("hosted MCP tools only read")
			}
			target, err := url.Parse(path)
			if err != nil || target.IsAbs() || !strings.HasPrefix(target.Path, "/v1/") {
				return fmt.Errorf("hosted MCP tool asked for an invalid route %q", path)
			}
			if workspace != "" {
				query := target.Query()
				query.Set("workspace", workspace)
				target.RawQuery = query.Encode()
			}
			req, err := http.NewRequestWithContext(context.WithValue(ctx, authContextKey{}, p), http.MethodGet, target.String(), nil)
			if err != nil {
				return err
			}
			rec := &mcpReplayRecorder{header: http.Header{}}
			routes.ServeHTTP(rec, req)
			if rec.overflow {
				return errors.New("the answer is too large; narrow the request")
			}
			if rec.status != 0 && (rec.status < 200 || rec.status > 299) {
				return fmt.Errorf("Paperboat answered HTTP %d: %s", rec.status, bytes.TrimSpace(rec.body.Bytes()))
			}
			var envelope struct {
				Data json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(rec.body.Bytes(), &envelope); err != nil {
				return fmt.Errorf("read the answer of %s: %w", target.Path, err)
			}
			return json.Unmarshal(envelope.Data, out)
		},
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

func marshalMCPResult(out any) (string, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(out); err != nil {
		return "", fmt.Errorf("encode the MCP tool result: %w", err)
	}
	return strings.TrimSpace(buf.String()), nil
}
