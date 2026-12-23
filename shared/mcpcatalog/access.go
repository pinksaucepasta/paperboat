package mcpcatalog

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/viewerallow"
)

// Who can open a link, with the rules of `pb tunnel access` and `pb preview access` (cli/cmd/pb/link_access.go).

type linkInput struct {
	Workspace
	Link  string `json:"link" jsonschema:"tunnel name, ID or address, or preview ID"`
	Route string `json:"route,omitempty" jsonschema:"route name or ID, for a tunnel with several HTTP routes: each has its own list"`
}

type accessInput struct {
	linkInput
	Access       string   `json:"access,omitempty"`
	AddPeople    []string `json:"add_people,omitempty" jsonschema:"emails, or *@domain for everyone at a domain, to let in after signing in"`
	RemovePeople []string `json:"remove_people,omitempty" jsonschema:"entries to take off the list"`
}

type linkAccess struct {
	kind, id, mode, route string
	signIn                bool
	tunnel                row
	routes                []row // every HTTP route of a tunnel, also when the call names one
	policy                struct {
		Audience      string   `json:"audience"`
		AllowedEmails []string `json:"allowed_emails"`
		EmailDomain   string   `json:"email_domain"`
		Generation    int64    `json:"generation"`
		Configured    bool     `json:"configured"`
	}
}

func (a linkAccess) people() []string {
	switch {
	case !a.policy.Configured:
	case a.policy.Audience == "specific_emails":
		return a.policy.AllowedEmails
	case a.policy.Audience == "email_domain":
		return []string{"*@" + a.policy.EmailDomain}
	}
	return nil
}

func (a linkAccess) show() row {
	out := row{"kind": a.kind, "id": a.id, "access": a.mode}
	people := a.people()
	if len(people) > 0 && a.mode != "team" {
		out["people"] = people
	}
	switch {
	case a.mode == "team":
		out["who"] = "teammates with access"
	case a.mode == "private" && len(people) == 0:
		out["who"] = "only the owner"
	case a.mode == "private":
		out["who"] = "the owner and the people listed, after signing in"
	case len(people) == 0 && (a.signIn || a.limited()):
		out["who"] = "only the owner"
	case len(people) > 0:
		out["who"] = "the owner and the people listed, after signing in"
	default:
		out["who"] = "anyone with the link"
	}
	return out
}

// limited: a public link held to a list of people.
func (a linkAccess) limited() bool { return a.policy.Configured && a.policy.Audience != "public" }

// access reads a link and the list of the one HTTP route meant.
func (c *Caller) access(ctx context.Context, in linkInput) (linkAccess, error) {
	var missing notFound
	tunnel, err := c.tunnel(ctx, in.Link)
	if errors.As(err, &missing) {
		preview, previewErr := c.preview(ctx, in.Link)
		if previewErr != nil {
			return linkAccess{}, errors.New("there is no tunnel or preview " + in.Link + " in this workspace; tunnel_list and preview_list show them")
		}
		a := linkAccess{kind: "preview", id: text(preview, "id"), mode: text(preview, "access_mode"), route: text(preview, "route_id"), signIn: text(preview, "effective_access") == signInFree}
		if text(sub(preview, "target"), "scheme") == "tcp" {
			a.route = ""
		}
		return a, c.readPolicy(ctx, &a)
	}
	if err != nil {
		return linkAccess{}, err
	}
	a := linkAccess{kind: "tunnel", id: text(tunnel, "id"), mode: text(tunnel, "access_mode"), signIn: text(tunnel, "effective_access") == signInFree, tunnel: tunnel}
	all, err := c.routes(ctx, a.id)
	if err != nil {
		return a, err
	}
	a.routes = slices.DeleteFunc(all, func(r row) bool { return text(r, "protocol") != "http" })
	routes := slices.DeleteFunc(slices.Clone(a.routes), func(r row) bool {
		return in.Route != "" && text(r, "id") != in.Route && text(r, "name") != in.Route
	})
	if in.Route != "" && len(routes) != 1 {
		return a, errors.New("the tunnel has no single HTTP route " + in.Route + "; tunnel_get shows its routes")
	}
	if len(routes) == 1 {
		a.route = text(routes[0], "id")
	}
	return a, c.readPolicy(ctx, &a)
}

// routes reads every route of a tunnel. It fails rather than leave some out: who a change lets in depends on all of them.
func (c *Caller) routes(ctx context.Context, tunnel string) ([]row, error) {
	var all []row
	query := url.Values{"limit": {"200"}}
	for range 25 {
		var page struct {
			Items      []row  `json:"items"`
			NextCursor string `json:"next_cursor"`
		}
		if err := c.get(ctx, &page, query, "tunnels", tunnel, "routes"); err != nil {
			return nil, err
		}
		all = append(all, page.Items...)
		if page.NextCursor == "" {
			return all, nil
		}
		query.Set("cursor", page.NextCursor)
	}
	return nil, errors.New("this tunnel has too many routes to check here; ask the person to change it in the console")
}

// accessKeys lists the keys scripts open the link with, never their secrets. A link that takes none has no list.
func (c *Caller) accessKeys(ctx context.Context, a linkAccess) ([]row, error) {
	var page struct {
		Items []row `json:"items"`
	}
	err := c.get(ctx, &page, nil, a.kind+"s", a.id, "access-keys")
	var refused *Error
	if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
		return nil, nil
	}
	keys := make([]row, 0, len(page.Items))
	for _, key := range page.Items {
		keys = append(keys, pick(key, "id", "name", "last_used_at", "stopped"))
	}
	return keys, err
}

type accessKeyInput struct {
	linkInput
	Key string `json:"key" jsonschema:"access key name or ID, from access_get"`
}

func deleteAccessKey(ctx context.Context, c *Caller, in accessKeyInput) (any, error) {
	a, err := c.access(ctx, in.linkInput)
	if err != nil {
		return nil, err
	}
	keys, err := c.accessKeys(ctx, a)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		if text(key, "id") == in.Key || text(key, "name") == in.Key {
			err := c.send(ctx, Request{Method: http.MethodDelete, Path: Path(a.kind+"s", a.id, "access-keys", text(key, "id"))}, nil)
			return row{"id": text(key, "id"), "name": text(key, "name"), "state": "deleted"}, err
		}
	}
	return nil, errors.New("this link has no access key " + in.Key + "; access_get shows them")
}

func (a linkAccess) policyPath() string {
	return Path("browser-access", "policies", a.kind, a.id, a.route)
}

func (c *Caller) readPolicy(ctx context.Context, a *linkAccess) error {
	if a.route == "" || a.mode == "team" {
		return nil
	}
	return c.send(ctx, Request{Method: http.MethodGet, Path: a.policyPath()}, &a.policy)
}

func setAccess(ctx context.Context, c *Caller, in accessInput) (any, error) {
	add, err := viewerallow.Canonical(in.AddPeople)
	if err != nil && len(in.AddPeople) > 0 {
		return nil, err
	}
	remove, err := viewerallow.Canonical(in.RemovePeople)
	if err != nil && len(in.RemovePeople) > 0 {
		return nil, err
	}
	people := len(add)+len(remove) > 0
	switch {
	case in.Access == "" && !people:
		return nil, errors.New("say what to change: access, add_people or remove_people")
	case in.Access == "team" && people:
		return nil, errors.New("a team link has no list of people; leave add_people and remove_people out")
	}
	a, err := c.access(ctx, in.linkInput)
	if err != nil {
		return nil, err
	}
	if in.Access == "" && people && a.mode == "team" {
		return nil, errors.New("a team link has no list of people; set access to private with the people to let in")
	}
	if people && a.route == "" {
		return nil, errors.New("name one HTTP route with route: each has its own list of people")
	}
	if a.mode == "team" && in.Access == "private" {
		if err := c.refuseKeptPeople(ctx, a, add); err != nil {
			return nil, err
		}
	}
	if in.Access != "" && in.Access != a.mode {
		if a.kind == "tunnel" {
			err = c.changeTunnel(ctx, a.tunnel, http.MethodPatch, "", row{"access_mode": in.Access}, nil)
		} else {
			err = c.send(ctx, Request{Method: http.MethodPatch, Path: Path("previews", a.id), Body: row{"access_mode": in.Access}}, nil)
		}
		if err != nil {
			return nil, err
		}
		if a, err = c.access(ctx, in.linkInput); err != nil {
			return nil, err
		}
	}
	if in.Access == "public" && !people && a.limited() && !a.signIn {
		if err := c.savePolicy(ctx, &a, row{"audience": "public"}); err != nil {
			return nil, err
		}
	}
	if people {
		if err := c.changePeople(ctx, &a, add, remove); err != nil {
			return nil, err
		}
	}
	return a.show(), nil
}

// refuseKeptPeople: a list kept from before the link was a team one counts again on a private link, on every HTTP route.
// That lets those people in, so they must be in the call the person approved.
func (c *Caller) refuseKeptPeople(ctx context.Context, a linkAccess, add []string) error {
	routes := a.routes
	if a.kind == "preview" && a.route != "" {
		routes = []row{{"id": a.route}}
	}
	for _, route := range routes {
		kept := a
		kept.mode, kept.route = "private", text(route, "id")
		if err := c.readPolicy(ctx, &kept); err != nil {
			return err
		}
		people := strings.Join(kept.people(), ", ")
		switch {
		case people == "":
		case kept.route != a.route: // add_people changes the one route named, so the call could not say this
			return errors.New("the route " + cmp.Or(text(route, "name"), kept.route) + " of this tunnel still has a list of people from before: " + people + ". Making the tunnel private lets them in; ask the person to change it in the console")
		case slices.ContainsFunc(kept.people(), func(entry string) bool { return !slices.Contains(add, entry) }):
			return errors.New("this link still has a list of people from before: " + people + ". Making it private lets them in; put them in add_people if the person wants that")
		}
	}
	return nil
}

func (c *Caller) savePolicy(ctx context.Context, a *linkAccess, body row) error {
	body["expected_generation"] = a.policy.Generation
	return c.send(ctx, Request{Method: http.MethodPut, Path: a.policyPath(), Body: body}, &a.policy)
}

func (c *Caller) changePeople(ctx context.Context, a *linkAccess, add, remove []string) error {
	for attempt := 0; ; attempt++ {
		list := slices.Clone(a.people())
		for _, entry := range remove {
			i := slices.Index(list, entry)
			if i < 0 {
				return errors.New(entry + " is not on the list")
			}
			list = slices.Delete(list, i, i+1)
		}
		for _, entry := range add {
			if !slices.Contains(list, entry) {
				list = append(list, entry)
			}
		}
		if len(list) > viewerallow.MaxEntries {
			return errors.New("a list holds at most 100 entries")
		}
		body := row{"audience": "specific_emails", "allowed_emails": list}
		if len(list) == 0 {
			// Taking the last person off never opens a link to everyone.
			if a.mode == "public" && !a.signIn {
				return errors.New("this is the last person on the list of a public link; set access to private, or to public to let anyone in")
			}
			body = row{"audience": "owner"}
		}
		err := c.savePolicy(ctx, a, body)
		var refused *Error
		if attempt == 2 || !errors.As(err, &refused) || !strings.HasPrefix(refused.Code, "viewer_policy_conflict") {
			return err
		}
		if err := c.readPolicy(ctx, a); err != nil { // someone else saved meanwhile
			return err
		}
	}
}
