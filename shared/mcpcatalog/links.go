package mcpcatalog

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
	"github.com/pinksaucepasta/paperboat/shared/viewerallow"
)

const tunnelScope = "tunnels:write"

var accessModes = []string{"private", "team", "public"}

type linkListInput struct {
	Workspace
	List
	Machines []string `json:"machines,omitempty" jsonschema:"only links served by these machines, by name or ID"`
	State    []string `json:"state,omitempty"`
	Search   string   `json:"search,omitempty" jsonschema:"part of a name, ID or address"`
}

type tunnelInput struct {
	Workspace
	Tunnel string `json:"tunnel" jsonschema:"tunnel name or ID"`
}

// TunnelCreate is a new tunnel.
type TunnelCreate struct {
	Workspace
	Machine   string `json:"machine" jsonschema:"the machine that serves it, by name or ID"`
	Name      string `json:"name" jsonschema:"1 to 63 letters, digits, dots, dashes or underscores"`
	Target    string `json:"target" jsonschema:"what it serves on that machine: a port, or a URL such as http://127.0.0.1:8080 or tcp://127.0.0.1:5432, or udp://127.0.0.1:19132, which needs access public: anyone can send to a UDP tunnel"`
	Subdomain string `json:"subdomain,omitempty" jsonschema:"for a web app: what its address starts with, such as my-shop; default a generated one"`
	Access    string `json:"access,omitempty" jsonschema:"who can open it: private is only the person (default)"`
	ExpiresIn string `json:"expires_in,omitempty" jsonschema:"end it after this long, such as 24h; default never"`
}

type tunnelUpdateInput struct {
	tunnelInput
	Name      string `json:"name,omitempty" jsonschema:"new name"`
	State     string `json:"state,omitempty" jsonschema:"paused takes it offline and keeps its address"`
	ExpiresIn string `json:"expires_in,omitempty" jsonschema:"end it this long from now, such as 24h"`
}

func linkTools() []Tool {
	return []Tool{
		New(Tool{Name: "tunnel_list", Title: "List tunnels", Toolset: "tunnels",
			Description: "List tunnels: addresses for a service on a machine. A temporary one ends by itself. Ended ones are left out unless asked for."},
			map[string][]string{"state": {"live", "paused", "ended"}}, nil,
			func(ctx context.Context, c *Caller, in linkListInput) (any, error) {
				machines, err := c.machines(ctx, in.Machines)
				if err != nil {
					return nil, err
				}
				filters := map[string][]string{"machine_id": ids(machines), "state": in.State, "q": {in.Search}}
				page, err := c.collect(ctx, in.List, filters, newestFirst("created_at"), nil, "tunnels")
				return page.each(tunnelRow), err
			}),
		New(Tool{Name: "tunnel_get", Title: "Show a tunnel", Toolset: "tunnels",
			Description: "Show a tunnel with its health, routes, custom domains and recent log lines: the place to look when a tunnel does not work."}, nil, nil, getTunnel),
		New(Tool{Name: "tunnel_create", Title: "Create a tunnel", Toolset: "tunnels", Kind: Change, OpenWorld: true, Scope: tunnelScope, Timeout: 2 * time.Minute,
			Description: "Give a service on a machine a lasting address. Private by default; team or public needs the person's approval."},
			map[string][]string{"access": accessModes},
			func(in TunnelCreate, names Names) string {
				if in.Access == "" || in.Access == "private" {
					return ""
				}
				return fmt.Sprintf("Create the tunnel %q to %q on %s and let %s open it.", in.Name, in.Target, names.Machine(in.Machine), audience(in.Access))
			}, createTunnel),
		New(Tool{Name: "tunnel_update", Title: "Change a tunnel", Toolset: "tunnels", Kind: Change, Scope: tunnelScope, Idempotent: true,
			Description: "Pause, resume, extend or rename a tunnel. Resuming, extending and renaming need the person's approval."},
			map[string][]string{"state": {"active", "paused"}},
			func(in tunnelUpdateInput, names Names) string {
				if in.State != "active" && in.ExpiresIn == "" && in.Name == "" {
					return ""
				}
				tunnel := names.tunnel(in.Tunnel)
				var changes []string
				if in.State == "active" {
					changes = append(changes, "Put "+tunnel+" back online: the people it is open to can open it again.")
				}
				if in.ExpiresIn != "" {
					changes = append(changes, "Keep "+tunnel+" open for "+strconv.Quote(in.ExpiresIn)+" from now.")
				}
				if in.Name != "" { // policy rules name tunnels, so a new name can bring one under another rule
					changes = append(changes, "Rename "+tunnel+" to "+strconv.Quote(in.Name)+". Access rules that use the new name then apply to it.")
				}
				return strings.Join(changes, " ")
			}, updateTunnel),
		New(Tool{Name: "tunnel_delete", Title: "Delete a tunnel", Toolset: "tunnels", Kind: Destroy, Idempotent: true, Scope: tunnelScope,
			Description: "Stop a temporary tunnel, or delete a lasting one and its address for good: that needs the person's approval, and tunnel_update can pause it instead."}, nil,
			func(in tunnelInput, names Names) string {
				tunnel, err := names.c.tunnel(names.ctx, in.Tunnel)
				if err == nil && tunnel["lease"] != nil { // it ends by itself anyway
					return ""
				}
				return "Delete " + called("tunnel", in.Tunnel, text(tunnel, "id"), text(tunnel, "name"), err) + ". Its address stops working for good."
			}, deleteTunnel),
		New(Tool{Name: "access_get", Title: "Show who can open a link", Toolset: "access",
			Description: "Show who can open a tunnel: its access mode, the people on its list, and the access keys scripts use. The person creates keys in the console or with pb; their secrets are never shown here."}, nil, nil,
			func(ctx context.Context, c *Caller, in linkInput) (any, error) {
				a, err := c.access(ctx, in)
				if err != nil {
					return nil, err
				}
				out := a.show()
				keys, err := c.accessKeys(ctx, a)
				if len(keys) > 0 {
					out["access_keys"] = keys
				}
				return out, err
			}),
		New(Tool{Name: "access_key_delete", Title: "Delete an access key", Toolset: "access", Kind: Destroy, Idempotent: true, Scope: tunnelScope,
			Description: "Delete an access key of a tunnel. Scripts and webhooks that use it stop working."}, nil,
			func(in accessKeyInput, names Names) string {
				return "Delete the access key " + strconv.Quote(in.Key) + " of " + names.link(in.linkInput) + ". Scripts and webhooks that use it stop working."
			}, deleteAccessKey),
		New(Tool{Name: "access_set", Title: "Change who can open a link", Toolset: "access", Kind: Change, Idempotent: true, OpenWorld: true, Scope: tunnelScope,
			Description: "Change who can open a tunnel. Setting access ends the access of everyone on its list: private is then only the person and add_people. Letting more people in needs the person's approval."},
			map[string][]string{"access": accessModes},
			func(in accessInput, names Names) string {
				var changes []string
				if in.Access == "team" || in.Access == "public" {
					changes = append(changes, "let "+audience(in.Access)+" open it")
				}
				if len(in.AddPeople) > 0 {
					// As it is stored: a look-alike domain shows its real letters. An invalid list is refused when it runs;
					// until then it is quoted, so no text in it reads as ours.
					people, err := viewerallow.Canonical(in.AddPeople)
					if err != nil {
						people = nil
						for _, entry := range in.AddPeople {
							people = append(people, strconv.Quote(entry))
						}
					}
					changes = append(changes, "let these people open it after signing in: "+strings.Join(people, ", "))
				}
				if len(changes) == 0 {
					return ""
				}
				return "Change who can open " + names.link(in.linkInput) + ": " + strings.Join(changes, "; ") + "."
			}, setAccess),
	}
}

func audience(mode string) string {
	if mode == "public" {
		return "anyone with the link"
	}
	return "teammates with access"
}

func tunnelRow(t row) row {
	out := pick(t, "id", "name", "created_at", "expires_at")
	out["state"], out["access"], out["url"] = text(t, "desired_state"), text(t, "access_mode"), text(t, "stable_endpoint")
	out["machine_id"] = text(t, "created_by_host_id")
	if target := sub(t, "target"); target != nil {
		out["target"] = text(target, "scheme") + "://" + text(target, "address")
	}
	if lease := sub(t, "lease"); lease != nil {
		out["temporary"], out["state"] = true, text(lease, "state")
	}
	if t["paused_by_plan"] == true {
		because := "over the Free plan's limit; it starts again by itself after an upgrade"
		if tunnelv1.RunsOnFree(texts(t, "protocols")) {
			because += ", or now when another web tunnel is paused and this one resumed"
		}
		out["paused_because"] = because
	}
	addVisitorNote(out, t)
	return out
}

// signInFree is tunnelv1.EffectiveAccessSignInFree: a public link of a Free workspace asks browser visitors to sign in.
const signInFree = "signin_required_free"

func addVisitorNote(out, link row) {
	if text(link, "effective_access") == signInFree {
		out["browser_visitors_sign_in"] = true
	}
}

// tunnel finds one tunnel by its exact ID, name or address.
func (c *Caller) tunnel(ctx context.Context, ref string) (row, error) {
	ref = strings.TrimSuffix(strings.TrimPrefix(ref, "https://"), "/")
	if err := reference("tunnel", ref); err != nil {
		return nil, err
	}
	page, err := c.collect(ctx, List{Limit: 200}, map[string][]string{"q": {strings.SplitN(ref, ".", 2)[0]}}, nil, func(t row) bool {
		return text(t, "id") == ref || text(t, "name") == ref || strings.TrimPrefix(text(t, "stable_endpoint"), "https://") == ref
	}, "tunnels")
	switch {
	case err != nil:
		return nil, err
	case len(page.Items) == 0:
		return nil, fmt.Errorf("there is no tunnel %q in this workspace; tunnel_list shows them", ref)
	case len(page.Items) > 1:
		return nil, fmt.Errorf("%q is the name of several tunnels; use an ID: %s", ref, strings.Join(ids(page.Items), ", "))
	}
	return page.Items[0], nil
}

// changeTunnel sends one change on the version of the tunnel that was read.
func (c *Caller) changeTunnel(ctx context.Context, tunnel row, method, action string, body, out any) error {
	path := Path("tunnels", text(tunnel, "id"))
	if action != "" {
		path = Path("tunnels", text(tunnel, "id"), action)
	}
	return c.send(ctx, Request{Method: method, Path: path, Body: body, IfMatch: text(tunnel, "etag"), IdempotencyKey: newKey()}, out)
}

func getTunnel(ctx context.Context, c *Caller, in struct {
	tunnelInput
	Logs int `json:"logs,omitempty" jsonschema:"recent log lines to include: 0 to 100, default 20"`
}) (any, error) {
	if in.Logs < 0 || in.Logs > 100 {
		return nil, errors.New("logs must be between 0 and 100")
	}
	if in.Logs == 0 {
		in.Logs = 20
	}
	tunnel, err := c.tunnel(ctx, in.Tunnel)
	if err != nil {
		return nil, err
	}
	id := text(tunnel, "id")
	out := tunnelRow(tunnel)
	var health row
	if err := c.get(ctx, &health, nil, "tunnels", id, "status"); err != nil {
		return nil, err
	}
	out["health"] = pick(health, "overall_code", "summary", "since", "repair_action", "dimensions", "flood_protection")
	var page struct {
		Items []row `json:"items"`
	}
	read := func(kind string, limit int, fields ...string) error {
		page.Items = nil
		if err := c.get(ctx, &page, url.Values{"limit": {strconv.Itoa(limit)}}, "tunnels", id, kind); err != nil {
			return err
		}
		list := []row{}
		for _, item := range page.Items {
			list = append(list, pick(item, fields...))
		}
		out[kind] = list
		return nil
	}
	if err := read("routes", 200, "id", "name", "protocol", "host_match", "path_prefix", "origin", "desired_state"); err != nil {
		return nil, err
	}
	if err := read("domains", 200, "id", "hostname", "state", "dns", "route_id"); err != nil {
		return nil, err
	}
	if err := read("logs", in.Logs, "occurred_at", "level", "component", "code", "message"); err != nil {
		return nil, err
	}
	return out, nil
}

// expiry is the time a duration from now ends.
func expiry(in string) (time.Time, error) {
	d, err := time.ParseDuration(in)
	if err != nil || d <= 0 {
		return time.Time{}, errors.New("expires_in must be a positive duration such as 24h")
	}
	return time.Now().UTC().Add(d), nil
}

func createTunnel(ctx context.Context, c *Caller, in TunnelCreate) (any, error) {
	if in.Access == "" {
		in.Access = "private"
	}
	if port, err := strconv.Atoi(in.Target); err == nil {
		in.Target = "http://127.0.0.1:" + strconv.Itoa(port)
	}
	if c.CreateTunnel != nil {
		tunnel, err := c.CreateTunnel(ctx, in)
		if err != nil {
			return nil, err
		}
		return tunnelRow(tunnel), nil
	}
	scheme, address, ok := strings.Cut(in.Target, "://")
	if !ok || address == "" {
		return nil, errors.New("target must be a port or a URL such as http://127.0.0.1:8080")
	}
	body := row{"name": in.Name, "access_mode": in.Access, "workspace": c.Workspace, "origin": row{"scheme": scheme, "address": strings.TrimSuffix(address, "/")}}
	if in.Subdomain != "" {
		body["subdomain"] = in.Subdomain
	}
	if in.ExpiresIn != "" {
		at, err := expiry(in.ExpiresIn)
		if err != nil {
			return nil, err
		}
		body["expires_at"] = at
	}
	machine, err := c.machine(ctx, in.Machine)
	if err != nil {
		return nil, err
	}
	var tunnel row
	if err := c.send(ctx, Request{Method: http.MethodPost, Path: Path("machines", text(machine, "id"), "tunnels"), Body: body, IdempotencyKey: newKey()}, &tunnel); err != nil {
		return nil, err
	}
	return tunnelRow(tunnel), nil
}

func updateTunnel(ctx context.Context, c *Caller, in tunnelUpdateInput) (any, error) {
	patch := row{}
	if in.Name != "" {
		patch["name"] = in.Name
	}
	if in.ExpiresIn != "" {
		at, err := expiry(in.ExpiresIn)
		if err != nil {
			return nil, err
		}
		patch["expires_at"] = at
	}
	if len(patch) == 0 && in.State == "" {
		return nil, errors.New("say what to change: name, state or expires_in")
	}
	tunnel, err := c.tunnel(ctx, in.Tunnel)
	if err != nil {
		return nil, err
	}
	id := text(tunnel, "id")
	if len(patch) > 0 {
		if err := c.changeTunnel(ctx, tunnel, http.MethodPatch, "", patch, nil); err != nil {
			return nil, err
		}
		if err := c.get(ctx, &tunnel, nil, "tunnels", id); err != nil {
			return nil, err
		}
	}
	if in.State != "" && in.State != text(tunnel, "desired_state") {
		action := "pause"
		if in.State == "active" {
			action = "resume"
		}
		if err := c.changeTunnel(ctx, tunnel, http.MethodPost, action, row{}, nil); err != nil {
			return nil, afterPart(nil, "name or expiry", len(patch) > 0, err)
		}
		if err := c.get(ctx, &tunnel, nil, "tunnels", id); err != nil {
			return nil, err
		}
	}
	return tunnelRow(tunnel), nil
}

func deleteTunnel(ctx context.Context, c *Caller, in tunnelInput) (any, error) {
	tunnel, err := c.tunnel(ctx, in.Tunnel)
	if err != nil {
		return nil, err
	}
	id, state := text(tunnel, "id"), "deleted"
	if tunnel["lease"] != nil {
		state = "stopped"
	}
	for attempt := 0; ; attempt++ {
		err = c.changeTunnel(ctx, tunnel, http.MethodDelete, "", row{}, nil)
		var refused *Error
		if attempt == 2 || tunnel["lease"] == nil || !errors.As(err, &refused) || refused.Code != "generation_conflict" {
			return row{"id": id, "name": text(tunnel, "name"), "state": state}, err
		}
		// The machine reports how a temporary tunnel is doing, which moves its version on.
		if err := c.get(ctx, &tunnel, nil, "tunnels", id); err != nil {
			return nil, err
		}
	}
}
