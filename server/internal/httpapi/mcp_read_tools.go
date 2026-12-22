package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/clientcaps"
)

// The hosted read tools beyond the first five (mcp_tools.go): each is the pb command of the same name with --json,
// answered from the server's own routes. Reads need no grant. What stays local-only needs this machine's runtime
// (status, auth_status, relay_list, send_*), is end-to-end encrypted (env_*) or needs account:read (recipes, API
// tokens, config status, team activity).

func init() {
	pageProps := []string{"workspace", "ephemeral", "cursor", "limit", "tunnel"}
	listProps := []string{"workspace", "limit", "all"}
	for name, tool := range map[string]hostedMCPTool{
		"preview_status":        {properties: []string{"workspace", "preview"}, run: mcpPreviewStatus},
		"tunnel_show":           {properties: []string{"workspace", "ephemeral", "tunnel"}, run: mcpTunnelRead("", false)},
		"tunnel_status":         {properties: []string{"workspace", "ephemeral", "tunnel"}, run: mcpTunnelStatus},
		"tunnel_logs":           {properties: pageProps, run: mcpTunnelRead("logs", true)},
		"tunnel_route_list":     {properties: pageProps, run: mcpTunnelRead("routes", true)},
		"tunnel_domain_list":    {properties: pageProps, run: mcpTunnelRead("domains", true)},
		"tunnel_policy_list":    {properties: []string{"workspace", "ephemeral"}, run: mcpTunnelPolicyList},
		"tunnel_policy_get":     {properties: []string{"workspace", "ephemeral", "policy"}, run: mcpTunnelPolicyGet},
		"team_invitations":      {properties: append([]string{"team", "q"}, listProps...), run: mcpTeamInvitations},
		"team_machine_requests": {properties: []string{"workspace", "team"}, run: mcpTeamMachineRequests},
		"session_list":          {properties: append([]string{"machine", "closed", "wide", "q", "state", "owner"}, listProps...), run: mcpSessionList},
		"domain_list":           {properties: []string{"workspace"}, run: mcpDomainList},
		"domain_show":           {properties: []string{"workspace", "domain"}, run: mcpDomainShow},
		"policy_get":            {properties: []string{"workspace", "version"}, run: mcpPolicyGet},
		"policy_versions":       {properties: listProps, run: mcpPolicyVersions},
		"policy_explain":        {properties: []string{"workspace", "src", "dst", "action", "port", "api_token"}, run: mcpPolicyExplain},
		"environments":          {properties: append([]string{"q", "state", "owner"}, listProps...), run: mcpEnvironments},
		"port_name_list":        {properties: []string{"workspace"}, run: mcpPortNameList},
	} {
		hostedMCPTools[name] = tool
	}
}

// mcpEnvelope is the JSON `pb` prints for the commands that write it through writeCLIJSON (cli/cmd/pb/json_output.go).
func mcpEnvelope(data any) map[string]any {
	return map[string]any{"schema_version": "1.0", "ok": true, "data": data}
}

// mcpListBound is the list bound of the pb list commands: limit (default and maximum from clientcaps), or all.
func mcpListBound(args map[string]any) (int, error) {
	caps := clientcaps.Merge(limits.Client())
	if argBool(args, "all") {
		return caps.ListAll, nil
	}
	n := argInt(args, "limit", caps.ListDefault)
	if n < 1 || n > caps.ListMax {
		return 0, fmt.Errorf("limit must be between 1 and %d; use all for more", caps.ListMax)
	}
	return n, nil
}

func mcpPreviewStatus(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	id, err := mcpResourceRef("preview", argString(args, "preview"))
	if err != nil {
		return nil, err
	}
	var lease map[string]any
	if err := api.Do(ctx, http.MethodGet, "/v1/previews"+mcpJoin(id), nil, &lease); err != nil {
		return nil, err
	}
	// pb prints the lease without its transport fields.
	delete(lease, "etag")
	delete(lease, "create_operation_id")
	return lease, nil
}

// mcpTunnelRead is `pb tunnel show|logs|route list|domain list`: resolve the tunnel, read one resource of it. paged
// adds the tunnel page flags (limit, cursor).
func mcpTunnelRead(suffix string, paged bool) func(context.Context, mcpAPI, map[string]any) (any, error) {
	return func(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
		path, query := "", ""
		if paged {
			values, err := mcpPageQuery(args)
			if err != nil {
				return nil, err
			}
			query = "?" + values.Encode()
		}
		id, err := mcpResolveTunnel(ctx, api, argString(args, "tunnel"))
		if err != nil {
			return nil, err
		}
		path = "/v1/tunnels" + mcpJoin(id)
		if suffix != "" {
			path += "/" + suffix
		}
		var out json.RawMessage
		err = api.Do(ctx, http.MethodGet, path+query, nil, &out)
		return out, err
	}
}

// mcpTunnelStatus is `pb tunnel status`: with ephemeral it is `pb preview status`.
func mcpTunnelStatus(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	if argBool(args, "ephemeral") {
		return mcpPreviewStatus(ctx, api, map[string]any{"preview": args["tunnel"]})
	}
	id, err := mcpResolveTunnel(ctx, api, argString(args, "tunnel"))
	if err != nil {
		return nil, err
	}
	var out json.RawMessage
	err = api.Do(ctx, http.MethodGet, "/v1/tunnels"+mcpJoin(id, "status"), nil, &out)
	return out, err
}

func mcpTunnelPolicyList(ctx context.Context, api mcpAPI, _ map[string]any) (any, error) {
	var out json.RawMessage
	err := api.Do(ctx, http.MethodGet, "/v1/lazy-policies", nil, &out)
	return out, err
}

var mcpLazyPolicyID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func mcpTunnelPolicyGet(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	id := argString(args, "policy")
	if !mcpLazyPolicyID.MatchString(id) {
		return nil, errors.New("policy must be a policy ID (letters, digits, - and _)")
	}
	var out json.RawMessage
	err := api.Do(ctx, http.MethodGet, "/v1/lazy-policies"+mcpJoin(id), nil, &out)
	return out, err
}

// mcpTeamInvitations is `pb team invitations [team]`: the pending invitations, one bounded list (a bare array).
func mcpTeamInvitations(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	maxItems, err := mcpListBound(args)
	if err != nil {
		return nil, err
	}
	filters := url.Values{"state": {"pending"}}
	if q := argString(args, "q"); q != "" {
		filters.Set("q", q)
	}
	path := "/v1/team-invitations"
	if team := argString(args, "team"); team != "" {
		if !validTeamIdentifier(team) {
			return nil, errors.New("use an exact team ID")
		}
		path = "/v1/teams" + mcpJoin(team, "invitations")
	} else {
		filters.Set("owner", "mine")
	}
	items, _, err := clientapi.CollectOffsetInventoryPage[map[string]any](ctx, api.Request, path, "items", filters, maxItems)
	return items, err
}

// mcpTeamMachineRequests is `pb team machine requests <team>`: the machine requests embedded in the team.
func mcpTeamMachineRequests(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	team := argString(args, "team")
	if !validTeamIdentifier(team) {
		return nil, errors.New("use an exact team ID")
	}
	var out struct {
		Requests []json.RawMessage `json:"machine_requests"`
	}
	if err := api.Do(ctx, http.MethodGet, "/v1/teams"+mcpJoin(team), nil, &out); err != nil {
		return nil, err
	}
	if out.Requests == nil {
		out.Requests = []json.RawMessage{}
	}
	return mcpEnvelope(out.Requests), nil
}

// mcpSessionList is `pb session list [machine]`: every session shared with the account, or one machine's.
func mcpSessionList(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	maxItems, err := mcpListBound(args)
	if err != nil {
		return nil, err
	}
	filters := mcpInventoryQuery(args)
	if closed, ok := args["closed"].(bool); ok {
		filters.Set("closed", strconv.FormatBool(closed))
	}
	if ref := argString(args, "machine"); ref != "" {
		machine, err := mcpResolveMachine(ctx, api, ref, nil)
		if err != nil {
			return nil, err
		}
		sessions, total, err := clientapi.CollectOffsetInventoryPage[map[string]any](ctx, api.Request, "/v1/machines"+mcpJoin(mcpString(machine, "id"), "terminal-sessions"), "items", filters, maxItems)
		if err != nil {
			return nil, err
		}
		return map[string]any{"version": "1", "environment": mcpEnvironment(machine), "sessions": sessions, "total": total}, nil
	}
	sessions, total, err := clientapi.CollectOffsetInventoryPage[map[string]any](ctx, api.Request, "/v1/terminal-sessions", "sessions", filters, maxItems)
	if err != nil {
		return nil, err
	}
	return map[string]any{"version": "1", "sessions": sessions, "total": total}, nil
}

func mcpDomains(ctx context.Context, api mcpAPI) ([]map[string]any, error) {
	var list struct {
		Items []map[string]any `json:"items"`
	}
	err := api.Do(ctx, http.MethodGet, "/v1/domains", nil, &list)
	if list.Items == nil {
		list.Items = []map[string]any{}
	}
	return list.Items, err
}

func mcpDomainList(ctx context.Context, api mcpAPI, _ map[string]any) (any, error) {
	domains, err := mcpDomains(ctx, api)
	if err != nil {
		return nil, err
	}
	return mcpEnvelope(map[string]any{"items": domains}), nil
}

func mcpDomainShow(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	ref := strings.TrimSuffix(strings.ToLower(argString(args, "domain")), ".")
	domains, err := mcpDomains(ctx, api)
	if err != nil {
		return nil, err
	}
	for _, d := range domains {
		if mcpString(d, "id") == ref || mcpString(d, "hostname") == ref {
			return mcpEnvelope(d), nil
		}
	}
	return nil, fmt.Errorf("no domain %s in this workspace; see domain_list", ref)
}

// mcpPolicyPath is a workspace's policy route; the workspace is the call's, personal when none is given.
func mcpPolicyPath(args map[string]any, rest string) string {
	ws := argString(args, "workspace")
	if ws == "" {
		ws = "personal"
	}
	return "/v1/workspaces/" + url.PathEscape(ws) + rest
}

func mcpPolicyGet(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	path := mcpPolicyPath(args, "/policy")
	if v := argInt(args, "version", 0); v > 0 {
		path += "?version=" + strconv.Itoa(v)
	}
	var out json.RawMessage
	err := api.Do(ctx, http.MethodGet, path, nil, &out)
	return out, err
}

// mcpPolicyVersions is `pb policy versions`: newest first, by keyset pages up to the bound.
func mcpPolicyVersions(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	maxItems, err := mcpListBound(args)
	if err != nil {
		return nil, err
	}
	versions, total, cursor := []json.RawMessage{}, 0, ""
	seen := map[string]bool{"": true}
	for len(versions) < maxItems {
		query := url.Values{"limit": {strconv.Itoa(min(maxItems-len(versions), clientcaps.Merge(limits.Client()).ListMax))}}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		var page struct {
			Versions   []json.RawMessage `json:"versions"`
			Total      int               `json:"total"`
			NextCursor string            `json:"next_cursor"`
		}
		if err := api.Do(ctx, http.MethodGet, mcpPolicyPath(args, "/policy/versions")+"?"+query.Encode(), nil, &page); err != nil {
			return nil, err
		}
		versions, total, cursor = append(versions, page.Versions...), page.Total, page.NextCursor
		if cursor == "" || len(page.Versions) == 0 || seen[cursor] || len(cursor) > 4096 {
			break
		}
		seen[cursor] = true
	}
	return map[string]any{"versions": versions, "total": total}, nil
}

// mcpPolicyExplain is `pb policy explain` against the saved policy (the local --file draft is not offered here).
func mcpPolicyExplain(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	src, dst, action := argString(args, "src"), argString(args, "dst"), argString(args, "action")
	if src == "" && dst == "" {
		return nil, errors.New("give src (who can reach what) or dst (what can be reached)")
	}
	if dst != "" && action == "" {
		return nil, errors.New("give the action to explain with dst")
	}
	body := map[string]any{}
	for key, value := range map[string]string{"src": src, "dst": dst, "action": action, "api_token": argString(args, "api_token")} {
		if value != "" {
			body[key] = value
		}
	}
	if port := argInt(args, "port", 0); port != 0 {
		body["port"] = port
	}
	var out json.RawMessage
	err := api.Do(ctx, http.MethodPost, mcpPolicyPath(args, "/policy/explain"), body, &out)
	return out, err
}

// mcpEnvironments is `pb environments`: the machines, without the version key machine_list adds.
func mcpEnvironments(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	maxItems, err := mcpListBound(args)
	if err != nil {
		return nil, err
	}
	query := mcpInventoryQuery(args)
	query.Set("sort", "alias")
	machines, total, err := clientapi.CollectKeysetPage[map[string]any](ctx, api.Request, "/v1/machines", query, maxItems)
	if err != nil {
		return nil, err
	}
	return map[string]any{"machines": machines, "total": total}, nil
}

func mcpPortNameList(ctx context.Context, api mcpAPI, _ map[string]any) (any, error) {
	var out struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := api.Do(ctx, http.MethodGet, "/v1/port-names", nil, &out); err != nil {
		return nil, err
	}
	if out.Items == nil {
		out.Items = []json.RawMessage{}
	}
	return out.Items, nil
}
