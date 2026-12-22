package mcpcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const accountScope = "account:read"

func workspaceTools() []Tool {
	return []Tool{
		New(Tool{Name: "team_get", Title: "Show a team", Toolset: "team",
			Description: "Show a team's members with their roles, its machines and its open invitations. overview lists the teams."}, nil, nil, getTeam),
		New(Tool{Name: "team_invite", Title: "Invite to a team", Toolset: "team", Kind: Change, OpenWorld: true, Scope: connectScope,
			Description: "Invite a person to a team by email, as a member. They get an email. Needs the person's approval."}, nil,
			func(in teamInviteInput, names Names) string {
				return "Invite " + strconv.Quote(in.Email) + " to " + names.team(in.Team) + ". As a member they get what the team's policy gives members, and a seat may be billed."
			}, inviteToTeam),
		New(Tool{Name: "policy_get", Title: "Show the access policy", Toolset: "policy",
			Description: "Show the workspace's access policy: who may do what on which machine, tunnel, preview and service. People change it in the console or with pb policy."}, nil, nil,
			func(ctx context.Context, c *Caller, _ Workspace) (any, error) {
				var policy row
				err := c.get(ctx, &policy, nil, "workspaces", c.Workspace, "policy")
				return pick(policy, "workspace", "version", "policy", "updated_at", "updated_by", "message", "names"), err
			}),
		New(Tool{Name: "policy_explain", Title: "Explain access", Toolset: "policy",
			Description: "Say who can do something and which rule decides. Give from, to and action for one answer; only to and action for everyone who can; only from for everything a person can do."},
			nil, nil, explainPolicy),
		New(Tool{Name: "activity", Title: "Show activity", Toolset: "account", Scope: accountScope,
			Description: "Show what happened in the workspace, newest first: who did what, when, from where and whether it was allowed."},
			map[string][]string{"area": {"account", "machines", "sessions", "network", "files", "environment", "team", "agents", "billing", "support", "other"}, "result": {"success", "denied"}},
			nil, showActivity),
		New(Tool{Name: "recipe_list", Title: "List recipes", Toolset: "account", Scope: accountScope,
			Description: "List recipes: what each sets up on a machine paired with it, and how many machines use it. Tokens are never shown."}, nil, nil,
			func(ctx context.Context, c *Caller, _ Workspace) (any, error) {
				var out row
				if err := c.get(ctx, &out, nil, "workspaces", c.Workspace, "recipes"); err != nil {
					return nil, err
				}
				return Page{Items: rows(out, "recipes")}.each(func(r row) row {
					return pick(r, "name", "revision", "recipe", "created_by", "updated_at", "expires_at", "last_used_at", "machines", "max_machines")
				}), nil
			}),
	}
}

// teamID is the team a call means: the one named, else the workspace when that is a team.
func (c *Caller) teamID(named string) (string, error) {
	if named == "" {
		named = c.Workspace
	}
	if named == "" || named == "personal" {
		return "", errors.New("name a team; overview lists them")
	}
	return named, reference("team", named)
}

func getTeam(ctx context.Context, c *Caller, in struct {
	Team string `json:"team,omitempty" jsonschema:"team ID; default the current workspace when it is a team"`
}) (any, error) {
	id, err := c.teamID(in.Team)
	if err != nil {
		return nil, err
	}
	var team row
	if err := c.get(ctx, &team, nil, "teams", id); err != nil {
		return nil, err
	}
	out := pick(team, "team_id", "display_name", "my_role", "member_count", "machine_count", "suspended", "sso_required", "approve_new_machines")
	for _, list := range []struct {
		name   string
		fields []string
	}{{"members", []string{"email", "display_name", "role", "active", "joined_at"}}, {"machines", []string{"machine_id", "id", "alias", "name", "owner_account", "online", "state"}}} {
		var page struct {
			Items      []row  `json:"items"`
			NextCursor string `json:"next_cursor"`
		}
		if err := c.get(ctx, &page, url.Values{"limit": {"100"}}, "teams", id, list.name); err != nil {
			return nil, err
		}
		found := []row{}
		for _, item := range page.Items {
			found = append(found, pick(item, list.fields...))
		}
		out[list.name] = found
		if page.NextCursor != "" {
			out[list.name+"_note"] = "only the first 100 are shown"
		}
	}
	var invitations struct {
		Items []row `json:"items"`
	}
	err = c.get(ctx, &invitations, url.Values{"state": {"pending"}, "limit": {"100"}, "offset": {"0"}}, "teams", id, "invitations")
	var refused *Error
	if errors.As(err, &refused) && refused.Status == http.StatusForbidden { // a member's role may not see them
		return out, nil
	}
	if len(invitations.Items) > 0 {
		list := []row{}
		for _, item := range invitations.Items {
			list = append(list, pick(item, "email", "role", "expires_at"))
		}
		out["invitations"] = list
	}
	return out, err
}

type teamInviteInput struct {
	Team  string `json:"team" jsonschema:"team ID"`
	Email string `json:"email"`
}

func inviteToTeam(ctx context.Context, c *Caller, in teamInviteInput) (any, error) {
	id, err := c.teamID(in.Team)
	if err != nil {
		return nil, err
	}
	if address, err := mail.ParseAddress(in.Email); err != nil || address.Address != in.Email || strings.ContainsFunc(in.Email, func(r rune) bool { return r > unicode.MaxASCII }) {
		return nil, errors.New("email must be one plain email address in ASCII letters")
	}
	var team row
	if err := c.get(ctx, &team, nil, "teams", id); err != nil {
		return nil, err
	}
	generation, _ := team["generation"].(float64)
	key := newKey()
	if err := c.send(ctx, Request{Method: http.MethodPost, Path: Path("teams", id, "invitations"), IdempotencyKey: key,
		Body: row{"operation_id": key, "expected_generation": int64(generation), "email": in.Email}}, nil); err != nil {
		return nil, err
	}
	return row{"team": id, "invited": in.Email}, nil
}

func explainPolicy(ctx context.Context, c *Caller, in struct {
	Workspace
	From   string `json:"from,omitempty" jsonschema:"user:<email> or another subject the policy names"`
	To     string `json:"to,omitempty" jsonschema:"machine:<name>, tag:<name>, preview:<name>, tunnel:<name>, service:<machine>/<name>"`
	Action string `json:"action,omitempty" jsonschema:"terminal, exec, files, ssh, ports or another action the policy names"`
	Port   int    `json:"port,omitempty"`
}) (any, error) {
	if in.From == "" && in.To == "" {
		return nil, errors.New("give from, to or both")
	}
	if in.To != "" && in.Action == "" {
		return nil, errors.New("give the action to explain with to")
	}
	body := row{}
	for name, value := range map[string]string{"src": in.From, "dst": in.To, "action": in.Action} {
		if value != "" {
			body[name] = value
		}
	}
	if in.Port != 0 {
		body["port"] = in.Port
	}
	var out json.RawMessage
	err := c.send(ctx, Request{Method: http.MethodPost, Path: Path("workspaces", c.Workspace, "policy", "explain"), Body: body}, &out)
	return out, err
}

func showActivity(ctx context.Context, c *Caller, in struct {
	Workspace
	List
	Machines []string `json:"machines,omitempty" jsonschema:"only what happened on these machines, by name or ID"`
	Area     []string `json:"area,omitempty"`
	Result   string   `json:"result,omitempty"`
	Actor    string   `json:"actor,omitempty" jsonschema:"email of the person who did it"`
	Search   string   `json:"search,omitempty"`
	Since    string   `json:"since,omitempty" jsonschema:"how far back, such as 24h, or a time such as 2026-01-31T00:00:00Z"`
}) (any, error) {
	since := in.Since
	if age, err := time.ParseDuration(since); err == nil && age > 0 {
		since = time.Now().UTC().Add(-age).Format(time.RFC3339)
	} else if since != "" {
		if _, err := time.Parse(time.RFC3339, since); err != nil {
			return nil, errors.New("since must be a duration such as 24h or a time such as 2026-01-31T00:00:00Z")
		}
	}
	machines, err := c.machines(ctx, in.Machines)
	if err != nil {
		return nil, err
	}
	page, err := c.collect(ctx, in.List, map[string][]string{"machine_id": ids(machines), "area": in.Area, "result": {in.Result}, "actor": {in.Actor}, "q": {in.Search}, "since": {since}, "workspace": {c.Workspace}},
		newestFirst("occurred_at"), nil, "activity")
	return page.each(func(e row) row {
		out := pick(e, "occurred_at", "action", "phrase", "reason", "ip", "details")
		if result := text(e, "result"); result != "success" {
			out["result"] = result
		}
		if actor := pick(sub(e, "actor"), "email", "kind"); len(actor) > 0 {
			out["actor"] = actor
		}
		if target := pick(sub(e, "target"), "kind", "name", "id"); len(target) > 0 {
			out["target"] = target
		}
		if machine := text(sub(e, "machine"), "name"); machine != "" {
			out["machine"] = machine
		}
		return out
	}), err
}

// overviewTool is the one call that tells an agent where it is.
var overviewTool = New(Tool{Name: "overview", Title: "Overview", Toolset: "overview",
	Description: "Start here: machines and what is online, tunnels, previews, services and teams in one small answer."}, nil, nil,
	func(ctx context.Context, c *Caller, _ Workspace) (any, error) {
		out := row{"workspace": c.Workspace}
		for name, value := range c.About {
			out[name] = value
		}
		var mu sync.Mutex
		var group sync.WaitGroup
		var failed []string
		part := func(name string, read func() (any, error)) {
			group.Go(func() {
				value, err := read()
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					failed = append(failed, name)
					return
				}
				out[name] = value
			})
		}
		count := func(state string, names string, show func(row) any, segments ...string) (any, error) {
			page, err := c.collect(ctx, List{Limit: overviewNames}, map[string][]string{"state": {state}}, nil, nil, segments...)
			if err != nil {
				return nil, err
			}
			list := []any{}
			for _, item := range page.Items {
				list = append(list, show(item))
			}
			found := row{names: list}
			if page.NextOffset > 0 {
				found["more"] = true
			}
			return found, nil
		}
		alias := func(m row) any { return text(m, "alias") }
		part("machines", func() (any, error) {
			machines := row{}
			for _, state := range []string{"online", "offline"} {
				var page struct {
					Total int   `json:"total"`
					Items []row `json:"items"`
				}
				if err := c.get(ctx, &page, url.Values{"state": {state}, "limit": {strconv.Itoa(overviewNames)}}, "machines"); err != nil {
					return nil, err
				}
				names := []any{}
				for _, m := range page.Items {
					names = append(names, alias(m))
				}
				machines[state] = row{"count": page.Total, "names": names}
			}
			return machines, nil
		})
		part("tunnels", func() (any, error) {
			return count("active", "active", func(t row) any { return pick(tunnelRow(t), "name", "url", "access") }, "tunnels")
		})
		part("previews", func() (any, error) {
			return count("active", "active", func(p row) any { return pick(previewRow(p), "id", "url", "access") }, "previews")
		})
		part("services", func() (any, error) {
			return count("", "published", func(s row) any { return text(s, "fqdn") }, "services")
		})
		part("teams", func() (any, error) {
			var teams []row
			err := c.get(ctx, &teams, nil, "teams")
			list := []row{}
			for _, team := range teams {
				if deleted, _ := team["deleted"].(bool); !deleted {
					list = append(list, pick(team, "team_id", "display_name", "my_role"))
				}
			}
			return list, err
		})
		group.Wait()
		if len(failed) > 0 {
			slices.Sort(failed)
			out["could_not_read"] = failed
		}
		return out, nil
	})

// overviewNames is how many names the overview lists per kind.
const overviewNames = 20
