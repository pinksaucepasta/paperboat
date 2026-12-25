package mcpcatalog

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/viewerallow"
)

// Who can open a link, with the rules of `pb tunnel access` (cli/cmd/pb/link_access.go).

type linkInput struct {
	Workspace
	Link string `json:"link" jsonschema:"tunnel name, ID or address"`
}

type accessInput struct {
	linkInput
	Access       string   `json:"access,omitempty"`
	AddPeople    []string `json:"add_people,omitempty" jsonschema:"emails, or *@domain for everyone at a domain, to let in after signing in"`
	RemovePeople []string `json:"remove_people,omitempty" jsonschema:"entries to take off the list"`
}

type linkAccess struct {
	id, mode string
	signIn   bool
	rules    bool // private, and a team's access rules let others in while it has no list
	web      bool // only a tunnel that serves HTTP has a list of people
	tunnel   row
	refused  error // the API shows the list to a person only, not to an API token
	policy   struct {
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
	out := row{"id": a.id, "access": a.mode}
	people := a.people()
	if len(people) > 0 && a.mode != "team" {
		out["people"] = people
	}
	others, _ := a.tunnel["allowed_viewers"].(float64)
	switch {
	case a.mode != "team" && a.refused != nil && others > 0:
		out["who"] = "the owner and the people on its list, which an API token cannot see"
	case a.mode == "team":
		out["who"] = "teammates with access"
	case len(people) > 0:
		out["who"] = "the owner and the people listed, after signing in"
	case a.rules && !a.policy.Configured:
		out["who"] = "the owner, and whoever an access rule allows"
	case a.mode == "private" || a.signIn || a.limited():
		out["who"] = "only the owner"
	default:
		out["who"] = "anyone with the link"
	}
	return out
}

// limited: a public link held to a list.
func (a linkAccess) limited() bool { return a.policy.Configured && a.policy.Audience != "public" }

// access reads a link and its list of people.
func (c *Caller) access(ctx context.Context, in linkInput) (linkAccess, error) {
	tunnel, err := c.tunnel(ctx, in.Link)
	if err != nil {
		return linkAccess{}, err
	}
	protocols, _ := tunnel["protocols"].([]any)
	rules, _ := tunnel["open_to_access_rules"].(bool)
	a := linkAccess{rules: rules, id: text(tunnel, "id"), mode: text(tunnel, "access_mode"), signIn: text(tunnel, "effective_access") == signInFree,
		web: slices.Contains(protocols, any("http")), tunnel: tunnel}
	return a, c.readPolicy(ctx, &a)
}

// accessKeys lists the keys scripts open the link with, never their secrets. A link that takes none has no list.
func (c *Caller) accessKeys(ctx context.Context, a linkAccess) ([]row, error) {
	var page struct {
		Items []row `json:"items"`
	}
	err := c.get(ctx, &page, nil, "tunnels", a.id, "access-keys")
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
			err := c.send(ctx, Request{Method: http.MethodDelete, Path: Path("tunnels", a.id, "access-keys", text(key, "id"))}, nil)
			return row{"id": text(key, "id"), "name": text(key, "name"), "state": "deleted"}, err
		}
	}
	return nil, errors.New("this link has no access key " + in.Key + "; access_get shows them")
}

func (a linkAccess) policyPath() string {
	return Path("browser-access", "policies", "tunnel", a.id)
}

func (c *Caller) readPolicy(ctx context.Context, a *linkAccess) error {
	if !a.web || a.mode == "team" {
		return nil
	}
	err := c.send(ctx, Request{Method: http.MethodGet, Path: a.policyPath()}, &a.policy)
	var refused *Error
	if errors.As(err, &refused) && strings.HasPrefix(refused.Code, "viewer_policy_needs_person") {
		a.refused = err
		return nil
	}
	return err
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
	case in.Access == "public" && people:
		return nil, errors.New("a public link is open to anyone; leave add_people and remove_people out, or leave access out to change its list")
	case in.Access != "" && len(remove) > 0:
		return nil, errors.New("setting access ends the access of everyone on the list; leave remove_people out")
	}
	a, err := c.access(ctx, in.linkInput)
	if err != nil {
		return nil, err
	}
	if in.Access == "" && people && a.mode == "team" {
		return nil, errors.New("a team link has no list of people; set access to private with the people to let in")
	}
	if people && !a.web {
		return nil, errors.New("only a web tunnel has a list of people")
	}
	if people && a.mode == "team" { // its list is read only once it is private: a refusal comes before it closes
		private := a
		private.mode = in.Access
		if err := c.readPolicy(ctx, &private); err != nil {
			return nil, err
		}
		a.refused = private.refused
	}
	if people && a.refused != nil {
		return nil, a.refused // before anything changes
	}
	if in.Access != "" { // also when it has that mode: the server ends its list of people with it
		if err := c.changeTunnel(ctx, a.tunnel, http.MethodPatch, "", row{"access_mode": in.Access}, nil); err != nil {
			return nil, err
		}
		if a, err = c.access(ctx, in.linkInput); err != nil {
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
