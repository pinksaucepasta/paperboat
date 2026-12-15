package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/machinename"
)

// The hosted write tools. Each does what the pb command of the same name does against the API (resolve the name the
// same way, send the same body, If-Match and Idempotency-Key) and returns the JSON `pb ... --json` prints. They run
// only for an authorization the person granted the tool's toolset, and a risky one only with the person's approval
// of exactly those arguments (mcp_calls.go); the route they replay then applies its own authorization.
//
// Not served here: tunnel create (needs a signed machine proof), tunnel route add/update (the route body is built by
// CLI-only code, and --tls-ca reads a local file), env set/unset (end-to-end encrypted) and send cancel (a peer
// request): they stay local-only in `pb mcp`.

func init() {
	for name, tool := range map[string]hostedMCPTool{
		"machine_rename":       {properties: []string{"workspace", "machine", "name"}, run: mcpMachineRename},
		"machine_availability": {properties: []string{"workspace", "machine", "mode"}, run: mcpMachineAvailability},
		"machine_revoke":       {properties: []string{"workspace", "machine"}, run: mcpMachineRevoke},
		"tunnel_rename":        {properties: mcpTunnelWriteProps("tunnel", "name"), run: mcpTunnelRename},
		"tunnel_extend":        {properties: mcpTunnelWriteProps("tunnel", "duration"), run: mcpTunnelExtend},
		"tunnel_pause":         {properties: mcpTunnelWriteProps("tunnel"), run: mcpTunnelState("pause")},
		"tunnel_resume":        {properties: mcpTunnelWriteProps("tunnel"), run: mcpTunnelState("resume")},
		"tunnel_delete":        {properties: mcpTunnelWriteProps("tunnel"), run: mcpTunnelDelete},
		"tunnel_route_remove":  {properties: mcpTunnelWriteProps("tunnel", "route"), run: mcpTunnelRouteRemove},
		"tunnel_domain_remove": {properties: mcpTunnelWriteProps("tunnel", "hostname"), run: mcpTunnelDomainRemove},
		"preview_stop":         {properties: []string{"workspace", "preview"}, run: mcpPreviewStop},
		"preview_delete":       {properties: []string{"workspace", "preview"}, run: mcpPreviewStop},
		"tunnel_stop":          {properties: []string{"workspace", "preview", "ephemeral"}, run: mcpPreviewStop},
		"session_rename":       {properties: []string{"workspace", "environment", "session", "new_name"}, run: mcpSessionRename},
		"session_close":        {properties: []string{"workspace", "environment", "session"}, run: mcpSessionClose},
		"session_delete":       {properties: []string{"workspace", "environment", "session"}, run: mcpSessionDelete},
		"team_invite":          {properties: []string{"workspace", "team", "email", "generation"}, run: mcpTeamInvite},
		"domain_remove":        {properties: []string{"workspace", "domain"}, run: mcpDomainRemove},
	} {
		hostedMCPTools[name] = tool
	}
}

// mcpTunnelWriteProps are the inputs every durable tunnel mutation shares in the catalog (pb's tunnelMutationWaitFlags
// and the ephemeral switch), then its own.
func mcpTunnelWriteProps(own ...string) []string {
	return append([]string{"workspace", "ephemeral", "wait", "timeout"}, own...)
}

func newMCPKey() string { return "operation_" + uuid.NewString() }

// mcpNoWait refuses wait: a hosted call is stateless and returns when the request does, so it returns the operation as
// pb does without --wait and the agent reads its state with the status tool.
func mcpNoWait(args map[string]any) error {
	if argBool(args, "wait") {
		return errors.New("wait is not available on the hosted server: call without wait (the operation is returned as pb returns it without --wait) and read its state with the status tool")
	}
	return nil
}

// mcpResourceRef is the tunnelCommand argument check of the pb commands (cli/cmd/pb/tunnel_support.go), which also
// keeps a path separator out of the replayed route.
func mcpResourceRef(kind, value string) (string, error) {
	if value == "" || value != strings.TrimSpace(value) || len(value) > 256 || strings.ContainsAny(value, "\x00\r\n/\\") || value == "." || value == ".." {
		return "", fmt.Errorf("%s is invalid", kind)
	}
	return value, nil
}

func mcpJoin(parts ...string) string {
	out := ""
	for _, p := range parts {
		out += "/" + url.PathEscape(p)
	}
	return out
}

// mcpNotFound is a name that matched nothing, so a tool may look elsewhere before giving up.
type mcpNotFound string

func (e mcpNotFound) Error() string { return string(e) }

func mcpString(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

// mcpMutation sends one write the way the pb tunnel commands do: the resource's ETag as If-Match and a fresh
// Idempotency-Key. It returns the answer's data, which is what pb prints.
func mcpMutation(ctx context.Context, api mcpAPI, method, path, etag string, body any) (json.RawMessage, error) {
	answer, err := api.Call(ctx, mcpCall{Method: method, Path: path, Body: body, IfMatch: etag, IdempotencyKey: newMCPKey()})
	return answer.Data, err
}

// mcpResolveMachine is resolveUserMachine (cli/cmd/pb/targets.go): the server filters by a substring of name and ID;
// an exact ID wins, else one name match, case-insensitively.
func mcpResolveMachine(ctx context.Context, api mcpAPI, ref string, filters url.Values) (map[string]any, error) {
	if _, err := mcpResourceRef("machine", ref); err != nil {
		return nil, err
	}
	query := url.Values{"q": {ref}}
	for k, v := range filters {
		query[k] = v
	}
	machines, _, err := clientapi.CollectKeysetPage[map[string]any](ctx, api.Request, "/v1/machines", query, 200)
	if err != nil {
		return nil, err
	}
	for _, m := range machines {
		if mcpString(m, "id") == ref {
			return m, nil
		}
	}
	var matches []map[string]any
	for _, m := range machines {
		if strings.EqualFold(mcpString(m, "alias"), ref) {
			matches = append(matches, m)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return nil, mcpNotFound(fmt.Sprintf("machine %q was not found; list machines with machine_list", ref))
	}
	ids := make([]string, 0, len(matches))
	for _, m := range matches {
		ids = append(ids, mcpString(m, "id"))
	}
	return nil, fmt.Errorf("%q matches machine IDs %s; use an exact ID", ref, strings.Join(ids, ", "))
}

func mcpMachineRename(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	if argString(args, "name") == "" {
		return nil, errors.New("the new machine name is empty")
	}
	machine, err := mcpResolveMachine(ctx, api, argString(args, "machine"), nil)
	if err != nil {
		return nil, err
	}
	var updated json.RawMessage
	if err := api.Do(ctx, http.MethodPatch, "/v1/machines/"+url.PathEscape(mcpString(machine, "id")), map[string]string{"alias": machinename.Sanitize(argString(args, "name"))}, &updated); err != nil {
		return nil, err
	}
	return map[string]any{"version": "1", "machine": updated, "outcome": "renamed"}, nil
}

func mcpMachineAvailability(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	mode := strings.ReplaceAll(argString(args, "mode"), "-", "_")
	if mode != "allow_sleep" && mode != "keep_awake" {
		return nil, errors.New("availability mode must be allow-sleep or keep-awake")
	}
	machine, err := mcpResolveMachine(ctx, api, argString(args, "machine"), nil)
	if err != nil {
		return nil, err
	}
	var version int64
	if availability, ok := machine["availability"].(map[string]any); ok {
		if v, ok := availability["desired_version"].(float64); ok {
			version = int64(v)
		}
	}
	id := mcpString(machine, "id")
	answer, err := api.Call(ctx, mcpCall{Method: http.MethodPut, Path: "/v1/machines/" + url.PathEscape(id) + "/availability-policy",
		Body: map[string]any{"expected_version": version, "mode": mode}, IdempotencyKey: newMCPKey()})
	if err != nil {
		return nil, err
	}
	var policy struct {
		Status          string `json:"status"`
		DesiredMode     string `json:"desired_mode"`
		DesiredVersion  int64  `json:"desired_version"`
		ObservedMode    string `json:"observed_mode"`
		ObservedVersion int64  `json:"observed_version"`
	}
	if err := json.Unmarshal(answer.Data, &policy); err != nil {
		return nil, fmt.Errorf("read the availability policy: %w", err)
	}
	outcome := "pending"
	if policy.Status == "applied" && policy.ObservedVersion == policy.DesiredVersion && policy.ObservedMode == policy.DesiredMode {
		outcome = "applied"
	}
	return map[string]any{"version": "1", "machine": map[string]string{"id": id, "alias": mcpString(machine, "alias")}, "availability": answer.Data, "outcome": outcome, "retry": "automatic"}, nil
}

func mcpMachineRevoke(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	ref := argString(args, "machine")
	machine, err := mcpResolveMachine(ctx, api, ref, nil)
	state := "confirmed"
	var missing mcpNotFound
	if errors.As(err, &missing) {
		// A disconnected machine is no longer listed by default; revoking it again is done, not a failure (pb machine revoke).
		if found, findErr := mcpResolveMachine(ctx, api, ref, url.Values{"state": {"disconnected"}}); findErr == nil {
			machine, state, err = found, "already_disconnected", nil
		}
	}
	if err != nil {
		return nil, err
	}
	id := mcpString(machine, "id")
	if state == "confirmed" {
		if _, err := api.Call(ctx, mcpCall{Method: http.MethodPost, Path: "/v1/machines/" + url.PathEscape(id) + "/disconnect"}); err != nil {
			return nil, err
		}
	}
	return map[string]any{"version": "1", "machine": map[string]string{"id": id, "alias": mcpString(machine, "alias"), "state": "disconnected"}, "outcome": state, "retry": "not_required"}, nil
}

// mcpCursorItems reads at most mcpMaxResolvePages pages of a cursor list (tunnels, routes, domains) and calls match on
// each item until it returns true, as pb's selector resolvers do.
const mcpMaxResolvePages = 10

func mcpFindItem(ctx context.Context, api mcpAPI, path string, filters url.Values, ambiguous error, match func(map[string]any) bool) (map[string]any, error) {
	cursor := ""
	seen := map[string]bool{"": true}
	var found map[string]any
	for range mcpMaxResolvePages {
		query := url.Values{"limit": {"200"}}
		for k, v := range filters {
			query[k] = v
		}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		var page struct {
			Items      []map[string]any `json:"items"`
			NextCursor string           `json:"next_cursor"`
		}
		if err := api.Do(ctx, http.MethodGet, path+"?"+query.Encode(), nil, &page); err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			if !match(item) {
				continue
			}
			if found != nil && mcpString(found, "id") != mcpString(item, "id") {
				return nil, ambiguous
			}
			found = item
		}
		if page.NextCursor == "" {
			return found, nil
		}
		if seen[page.NextCursor] || len(page.NextCursor) > 4096 {
			return nil, errors.New("the list did not advance")
		}
		seen[page.NextCursor] = true
		cursor = page.NextCursor
	}
	return nil, errors.New("too many pages to resolve the name; use an exact ID")
}

// mcpResolveTunnel is resolveTunnelSelector (cli/cmd/pb/tunnel_selector.go): an exact ID or exact name.
func mcpResolveTunnel(ctx context.Context, api mcpAPI, ref string) (string, error) {
	if _, err := mcpResourceRef("tunnel", ref); err != nil {
		return "", err
	}
	tunnel, err := mcpFindItem(ctx, api, "/v1/tunnels", url.Values{"q": {ref}}, errors.New("the tunnel name matches more than one tunnel; use its ID"),
		func(t map[string]any) bool { return mcpString(t, "id") == ref || mcpString(t, "name") == ref })
	if err != nil {
		return "", err
	}
	if tunnel == nil {
		return "", errors.New("the tunnel was not found (tunnel_not_found); list your tunnels with tunnel_list")
	}
	return mcpString(tunnel, "id"), nil
}

// mcpTunnelETag reads the tunnel and returns its ETag, the version a change must name.
func mcpTunnelETag(ctx context.Context, api mcpAPI, id string) (string, error) {
	var tunnel map[string]any
	if err := api.Do(ctx, http.MethodGet, "/v1/tunnels"+mcpJoin(id), nil, &tunnel); err != nil {
		return "", err
	}
	return mcpString(tunnel, "etag"), nil
}

// mcpPatchTunnel is patchTunnel (cli/cmd/pb/tunnel_rename.go): read the current version, then PATCH on it.
func mcpPatchTunnel(ctx context.Context, api mcpAPI, args map[string]any, patch func() (map[string]any, error)) (any, error) {
	if err := mcpNoWait(args); err != nil {
		return nil, err
	}
	body, err := patch()
	if err != nil {
		return nil, err
	}
	id, err := mcpResolveTunnel(ctx, api, argString(args, "tunnel"))
	if err != nil {
		return nil, err
	}
	etag, err := mcpTunnelETag(ctx, api, id)
	if err != nil {
		return nil, err
	}
	return mcpMutation(ctx, api, http.MethodPatch, "/v1/tunnels"+mcpJoin(id), etag, body)
}

func mcpTunnelRename(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	return mcpPatchTunnel(ctx, api, args, func() (map[string]any, error) {
		name := argString(args, "name")
		if name == "" || len(name) > 63 {
			return nil, errors.New("the tunnel name is invalid")
		}
		return map[string]any{"name": name}, nil
	})
}

func mcpTunnelExtend(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	return mcpPatchTunnel(ctx, api, args, func() (map[string]any, error) {
		duration, err := time.ParseDuration(argString(args, "duration"))
		if err != nil || duration <= 0 {
			return nil, errors.New("duration is required and must be positive, for example 24h")
		}
		return map[string]any{"expires_at": time.Now().UTC().Add(duration)}, nil
	})
}

func mcpTunnelState(action string) func(context.Context, mcpAPI, map[string]any) (any, error) {
	return func(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
		if err := mcpNoWait(args); err != nil {
			return nil, err
		}
		id, err := mcpResolveTunnel(ctx, api, argString(args, "tunnel"))
		if err != nil {
			return nil, err
		}
		etag, err := mcpTunnelETag(ctx, api, id)
		if err != nil {
			return nil, err
		}
		return mcpMutation(ctx, api, http.MethodPost, "/v1/tunnels"+mcpJoin(id, action), etag, struct{}{})
	}
}

// mcpTunnelDelete is `pb tunnel delete`: --ephemeral deletes a preview instead.
func mcpTunnelDelete(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	if argBool(args, "ephemeral") {
		return mcpPreviewStop(ctx, api, map[string]any{"preview": args["tunnel"]})
	}
	if err := mcpNoWait(args); err != nil {
		return nil, err
	}
	id, err := mcpResolveTunnel(ctx, api, argString(args, "tunnel"))
	if err != nil {
		return nil, err
	}
	etag, err := mcpTunnelETag(ctx, api, id)
	if err != nil {
		return nil, err
	}
	return mcpMutation(ctx, api, http.MethodDelete, "/v1/tunnels"+mcpJoin(id), etag, struct{}{})
}

// mcpTunnelRouteRemove is `pb tunnel route remove`: a route by ID or exact name.
func mcpTunnelRouteRemove(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	if err := mcpNoWait(args); err != nil {
		return nil, err
	}
	tunnelID, err := mcpResolveTunnel(ctx, api, argString(args, "tunnel"))
	if err != nil {
		return nil, err
	}
	ref, err := mcpResourceRef("route", argString(args, "route"))
	if err != nil {
		return nil, err
	}
	route, err := mcpFindItem(ctx, api, "/v1/tunnels"+mcpJoin(tunnelID, "routes"), nil, errors.New("the route name matches more than one route; use its ID"),
		func(r map[string]any) bool { return mcpString(r, "id") == ref || mcpString(r, "name") == ref })
	if err != nil {
		return nil, err
	}
	if route == nil {
		return nil, errors.New("tunnel route was not found; list routes with tunnel_route_list")
	}
	return mcpMutation(ctx, api, http.MethodDelete, "/v1/tunnels"+mcpJoin(tunnelID, "routes", mcpString(route, "id")), mcpString(route, "etag"), struct{}{})
}

// mcpTunnelDomainRemove is `pb tunnel domain remove`: a domain by ID or hostname, case-insensitively.
func mcpTunnelDomainRemove(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	if err := mcpNoWait(args); err != nil {
		return nil, err
	}
	tunnelID, err := mcpResolveTunnel(ctx, api, argString(args, "tunnel"))
	if err != nil {
		return nil, err
	}
	ref, err := mcpResourceRef("hostname", argString(args, "hostname"))
	if err != nil {
		return nil, err
	}
	domain, err := mcpFindItem(ctx, api, "/v1/tunnels"+mcpJoin(tunnelID, "domains"), nil, errors.New("the hostname matches more than one domain; use its ID"),
		func(d map[string]any) bool {
			return mcpString(d, "id") == ref || strings.EqualFold(mcpString(d, "hostname"), ref)
		})
	if err != nil {
		return nil, err
	}
	if domain == nil {
		return nil, errors.New("tunnel domain was not found; list domains with tunnel_domain_list")
	}
	return mcpMutation(ctx, api, http.MethodDelete, "/v1/tunnels"+mcpJoin(tunnelID, "domains", mcpString(domain, "id")), mcpString(domain, "etag"), struct{}{})
}

// mcpPreviewStop is `pb preview stop` (cli/internal/api/preview_lease.go StopPreviewLease): read the lease for its
// ETag, DELETE on it, and read again when the owner renewed it in between (generation_conflict), three tries, one key.
func mcpPreviewStop(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	id, err := mcpResourceRef("preview", argString(args, "preview"))
	if err != nil {
		return nil, err
	}
	key := newMCPKey()
	var lastErr error
	for range 3 {
		read, err := api.Call(ctx, mcpCall{Method: http.MethodGet, Path: "/v1/previews" + mcpJoin(id)})
		if err != nil {
			return nil, err
		}
		if read.ETag == "" {
			return nil, errors.New("the preview has no version to stop; try again")
		}
		answer, err := api.Call(ctx, mcpCall{Method: http.MethodDelete, Path: "/v1/previews" + mcpJoin(id), IfMatch: read.ETag, IdempotencyKey: key})
		var apiErr *mcpAPIError
		if errors.As(err, &apiErr) && apiErr.Code == "generation_conflict" {
			lastErr = err
			continue
		}
		return answer.Data, err
	}
	return nil, lastErr
}

// mcpSessionTarget resolves the machine and the session of a session tool: the session by ID or name, case-insensitively
// (cli/cmd/pb/targets.go resolveTerminalSession).
func mcpSessionTarget(ctx context.Context, api mcpAPI, args map[string]any) (machine, session map[string]any, err error) {
	if machine, err = mcpResolveMachine(ctx, api, argString(args, "environment"), nil); err != nil {
		return nil, nil, err
	}
	ref, err := mcpResourceRef("session", argString(args, "session"))
	if err != nil {
		return nil, nil, err
	}
	sessions, err := clientapi.CollectOffsetInventory[map[string]any](ctx, api.Request, "/v1/machines"+mcpJoin(mcpString(machine, "id"), "terminal-sessions"), "items", url.Values{"live": {"false"}})
	if err != nil {
		return nil, nil, err
	}
	i := slices.IndexFunc(sessions, func(s map[string]any) bool {
		return mcpString(s, "id") == ref || strings.EqualFold(mcpString(s, "name"), ref)
	})
	if i < 0 {
		return nil, nil, fmt.Errorf("terminal session %q was not found on this machine; list them with session_list", ref)
	}
	return machine, sessions[i], nil
}

func mcpSessionPath(machine, session map[string]any, suffix ...string) string {
	return "/v1/machines" + mcpJoin(append([]string{mcpString(machine, "id"), "terminal-sessions", mcpString(session, "id")}, suffix...)...)
}

func mcpEnvironment(machine map[string]any) map[string]string {
	return map[string]string{"id": mcpString(machine, "id"), "kind": "machine", "alias": mcpString(machine, "alias")}
}

func mcpSessionRename(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	name := argString(args, "new_name")
	if name == "" || len(name) > 128 {
		return nil, errors.New("the new session name is invalid")
	}
	machine, session, err := mcpSessionTarget(ctx, api, args)
	if err != nil {
		return nil, err
	}
	if isDefault, _ := session["is_default"].(bool); isDefault {
		return nil, errors.New("the default session cannot be renamed")
	}
	var updated json.RawMessage
	if err := api.Do(ctx, http.MethodPatch, mcpSessionPath(machine, session), map[string]string{"name": name}, &updated); err != nil {
		return nil, err
	}
	return mcpEnvelope(map[string]any{"environment": mcpEnvironment(machine), "session": updated}), nil
}

func mcpSessionClose(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	machine, session, err := mcpSessionTarget(ctx, api, args)
	if err != nil {
		return nil, err
	}
	var result struct {
		OperationState string `json:"operation_state"`
	}
	if err := api.Do(ctx, http.MethodPost, mcpSessionPath(machine, session, "close"), nil, &result); err != nil {
		return nil, err
	}
	if result.OperationState != "pending" && result.OperationState != "applied" {
		return nil, errors.New("Paperboat answered with an unknown close state")
	}
	state := "closing"
	if result.OperationState == "applied" {
		state = "closed"
	}
	return map[string]any{"version": "1", "environment": mcpEnvironment(machine), "session_id": mcpString(session, "id"), "state": state, "operation_state": result.OperationState}, nil
}

func mcpSessionDelete(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	machine, session, err := mcpSessionTarget(ctx, api, args)
	if err != nil {
		return nil, err
	}
	if isDefault, _ := session["is_default"].(bool); isDefault {
		return nil, errors.New("the default session cannot be deleted")
	}
	if mcpString(session, "state") != "closed" {
		return nil, errors.New("only a closed session can be deleted; close it first with session_close")
	}
	if err := api.Do(ctx, http.MethodDelete, mcpSessionPath(machine, session), nil, nil); err != nil {
		return nil, err
	}
	return map[string]any{"version": "1", "environment": mcpEnvironment(machine), "session_id": mcpString(session, "id"), "deleted": true}, nil
}

// mcpTeamInvite is `pb team invite` (cli/cmd/pb/team_command.go): the team's exact ID, the team's current generation
// and a valid email; the operation ID doubles as the Idempotency-Key.
func mcpTeamInvite(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	team, email, generation := argString(args, "team"), argString(args, "email"), argInt(args, "generation", 0)
	if generation < 1 {
		return nil, errors.New("generation must be the current positive team generation (team_get shows it)")
	}
	address, err := mail.ParseAddress(email)
	if !validTeamIdentifier(team) || err != nil || address.Address != email {
		return nil, errors.New("use an exact team ID and a valid email address")
	}
	operation := newMCPKey()
	answer, err := api.Call(ctx, mcpCall{Method: http.MethodPost, Path: "/v1/teams" + mcpJoin(team, "invitations"), IdempotencyKey: operation,
		Body: map[string]any{"operation_id": operation, "expected_generation": generation, "email": email}})
	return answer.Data, err
}

// mcpDomainRemove is `pb domain remove`: a workspace domain by hostname or ID that no tunnel or preview uses.
func mcpDomainRemove(ctx context.Context, api mcpAPI, args map[string]any) (any, error) {
	ref := strings.TrimSuffix(strings.ToLower(argString(args, "domain")), ".")
	var list struct {
		Items []struct {
			ID       string            `json:"id"`
			Hostname string            `json:"hostname"`
			UsedBy   []json.RawMessage `json:"used_by"`
		} `json:"items"`
	}
	if err := api.Do(ctx, http.MethodGet, "/v1/domains", nil, &list); err != nil {
		return nil, err
	}
	for _, d := range list.Items {
		if d.ID != ref && d.Hostname != ref {
			continue
		}
		if len(d.UsedBy) > 0 {
			return nil, fmt.Errorf("%s is used by %d hostnames; remove those first (tunnel_domain_remove)", d.Hostname, len(d.UsedBy))
		}
		if err := api.Do(ctx, http.MethodDelete, "/v1/domains"+mcpJoin(d.ID), nil, nil); err != nil {
			return nil, err
		}
		return mcpEnvelope(map[string]any{"removed": d.ID, "hostname": d.Hostname}), nil
	}
	return nil, fmt.Errorf("no domain %s in this workspace; see domain_list", ref)
}
