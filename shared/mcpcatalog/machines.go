package mcpcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/shared/machinename"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

const connectScope = "machines:connect"

func newKey() string { return "operation_" + uuid.NewString() }

type machineListInput struct {
	Workspace
	List
	Machines []string `json:"machines,omitempty" jsonschema:"only these machines, by name or ID"`
	State    []string `json:"state,omitempty"`
	Platform []string `json:"platform,omitempty"`
	Tags     []string `json:"tags,omitempty" jsonschema:"machines with any of these policy tags"`
	Search   string   `json:"search,omitempty" jsonschema:"part of a name, ID or local address"`
}

type machineInput struct {
	Workspace
	Machine string `json:"machine" jsonschema:"machine name or ID"`
}

type machineUpdateInput struct {
	machineInput
	Name          string `json:"name,omitempty" jsonschema:"new name"`
	KeepAwake     *bool  `json:"keep_awake,omitempty" jsonschema:"true keeps the machine from sleeping, false lets it sleep"`
	OfferExitNode *bool  `json:"offer_exit_node,omitempty" jsonschema:"offer the machine as an exit node, for browser traffic of the people the policy allows"`
}

func machineTools() []Tool {
	return []Tool{
		New(Tool{Name: "machine_list", Title: "List machines", Toolset: "machines",
			Description: "List machines with their state, platform and tags. Every filter takes several values, so one call covers many machines."},
			map[string][]string{"state": {"online", "offline", "pending"}, "platform": {"linux", "macos", "windows"}}, nil, listMachines),
		New(Tool{Name: "machine_get", Title: "Show machines", Toolset: "machines",
			Description: "Show machines in full: versions, health, availability, SSH, updates and what the person may do on them."}, nil, nil,
			func(ctx context.Context, c *Caller, in struct {
				Workspace
				Machines []string `json:"machines" jsonschema:"machine names or IDs, up to 10"`
			}) (any, error) {
				if len(in.Machines) == 0 || len(in.Machines) > 10 {
					return nil, errors.New("name 1 to 10 machines")
				}
				found, err := c.machines(ctx, in.Machines)
				for i := range found {
					found[i] = machineDetail(found[i])
				}
				return found, err
			}),
		New(Tool{Name: "machine_update", Title: "Change a machine", Toolset: "machines", Kind: Change, Idempotent: true, OpenWorld: true, Scope: connectScope,
			Description: "Rename a machine, keep it awake or let it sleep, or offer it as an exit node. Renaming and offering need the person's approval."}, nil,
			func(in machineUpdateInput, names Names) string {
				offers := in.OfferExitNode != nil && *in.OfferExitNode
				if in.Name == "" && !offers {
					return ""
				}
				machine := names.Machine(in.Machine)
				var changes []string
				if in.Name != "" {
					// Policy rules name machines, so a new name can bring a machine under another rule.
					changes = append(changes, "Rename "+machine+" to "+strconv.Quote(machinename.Sanitize(in.Name))+". Access rules that use the new name then apply to it.")
				}
				if offers {
					changes = append(changes, "Offer "+machine+" as an exit node: people your policy allows can then send their browser traffic through it.")
				}
				return strings.Join(changes, " ")
			}, updateMachine),
		New(Tool{Name: "machine_revoke", Title: "Remove a machine", Toolset: "machines", Kind: Destroy, Idempotent: true, Scope: connectScope,
			Description: "Disconnect a machine from Paperboat for good: its sessions, previews and tunnels end, and it must be paired again to come back. Needs the person's approval."}, nil,
			func(in machineInput, names Names) string {
				return "Remove " + names.Machine(in.Machine) + " from Paperboat. Its sessions, previews and tunnels end, and it must be paired again to come back."
			},
			func(ctx context.Context, c *Caller, in machineInput) (any, error) {
				machine, err := c.machine(ctx, in.Machine)
				if err != nil {
					return nil, err
				}
				id := text(machine, "id")
				if err := c.send(ctx, Request{Method: http.MethodPost, Path: Path("machines", id, "disconnect")}, nil); err != nil {
					return nil, err
				}
				return row{"id": id, "name": text(machine, "alias"), "state": "removed"}, nil
			}),
	}
}

func listMachines(ctx context.Context, c *Caller, in machineListInput) (any, error) {
	if len(in.Machines) > 0 { // named machines: the other filters still apply
		found, err := c.machines(ctx, in.Machines)
		if err != nil {
			return nil, err
		}
		limit, offset, err := in.bounds()
		if err != nil {
			return nil, err
		}
		if len(in.State)+len(in.Platform)+len(in.Tags) > 0 || in.Search != "" {
			return nil, errors.New("give either machines or filters, not both")
		}
		return paged(found, limit, offset).each(machineRow), nil
	}
	page, err := c.collect(ctx, in.List, map[string][]string{"state": in.State, "platform": in.Platform, "tag": in.Tags, "q": {in.Search}}, byField("alias"), nil, "machines")
	return page.each(machineRow), err
}

func machineRow(m row) row {
	out := pick(m, "id", "online", "state", "platform", "tags", "last_seen_at", "exit_node_offered", "shared", "recipe")
	out["name"] = text(m, "alias")
	if online, _ := m["online"].(bool); online {
		delete(out, "last_seen_at")
	}
	for _, flag := range []string{"exit_node_offered", "shared"} {
		if on, _ := out[flag].(bool); !on {
			delete(out, flag)
		}
	}
	if kind := text(m, "device_type"); kind != "" {
		out["type"] = kind
	}
	return out
}

func machineDetail(m row) row {
	out := machineRow(m)
	for name, value := range pick(m, "architecture", "ownership", "owner_team_id", "workspace_root", "assigned_ip", "can_manage", "network_approved", "permissions",
		"runtime_versions", "availability", "runtime_diagnostics", "enrolled_at", "last_seen_at", "update") {
		out[name] = value
	}
	if ssh := sub(m, "ssh"); ssh != nil {
		out["ssh"] = pick(ssh, "os_user", "port", "unreachable", "host_key_conflict")
	}
	return out
}

// Machine finds one machine by name or ID, for tools outside this package.
func (c *Caller) Machine(ctx context.Context, ref string) (map[string]any, error) {
	return c.machine(ctx, ref)
}

// machine finds one machine: an exact ID wins, else the one machine of that name in any letter case.
func (c *Caller) machine(ctx context.Context, ref string) (row, error) {
	if err := reference("machine", ref); err != nil {
		return nil, err
	}
	var page struct {
		Items []row `json:"items"`
	}
	if err := c.get(ctx, &page, url.Values{"q": {ref}, "limit": {"200"}}, "machines"); err != nil {
		return nil, err
	}
	var named []row
	for _, m := range page.Items {
		if text(m, "id") == ref {
			return m, nil
		}
		if strings.EqualFold(text(m, "alias"), ref) {
			named = append(named, m)
		}
	}
	switch len(named) {
	case 0:
		return nil, fmt.Errorf("there is no machine %q in this workspace; machine_list shows them", ref)
	case 1:
		return named[0], nil
	}
	return nil, fmt.Errorf("%q is the name of several machines; use an ID: %s", ref, strings.Join(ids(named), ", "))
}

func updateMachine(ctx context.Context, c *Caller, in machineUpdateInput) (any, error) {
	if in.Name == "" && in.KeepAwake == nil && in.OfferExitNode == nil {
		return nil, errors.New("say what to change: name, keep_awake or offer_exit_node")
	}
	machine, err := c.machine(ctx, in.Machine)
	if err != nil {
		return nil, err
	}
	id := text(machine, "id")
	out := row{"id": id, "name": text(machine, "alias")}
	if in.Name != "" {
		var updated row
		if err := c.send(ctx, Request{Method: http.MethodPatch, Path: Path("machines", id), Body: row{"alias": machinename.Sanitize(in.Name)}}, &updated); err != nil {
			return nil, err
		}
		out["name"] = text(updated, "alias")
	}
	if in.KeepAwake != nil {
		mode := "allow_sleep"
		if *in.KeepAwake {
			mode = "keep_awake"
		}
		version, _ := sub(machine, "availability")["desired_version"].(float64)
		var policy row
		if err := c.send(ctx, Request{Method: http.MethodPut, Path: Path("machines", id, "availability-policy"), IdempotencyKey: newKey(),
			Body: row{"expected_version": int64(version), "mode": mode}}, &policy); err != nil {
			return out, afterPart(out, "name", in.Name != "", err)
		}
		out["availability"] = pick(policy, "desired_mode", "status")
	}
	if in.OfferExitNode != nil {
		if err := c.send(ctx, Request{Method: http.MethodPut, Path: Path("machines", id, "exit-node"), Body: row{"offered": *in.OfferExitNode}}, nil); err != nil {
			return out, afterPart(out, "earlier changes", in.Name != "" || in.KeepAwake != nil, err)
		}
		out["exit_node_offered"] = *in.OfferExitNode
	}
	return out, nil
}

// afterPart says that an earlier part of a change was already made when a later one failed.
func afterPart(_ row, what string, changed bool, err error) error {
	if !changed {
		return err
	}
	return fmt.Errorf("%w (already changed: %s)", err, what)
}

type sessionInput struct {
	machineInput
	Session string `json:"session" jsonschema:"session name or ID"`
}

func sessionTools() []Tool {
	return []Tool{
		New(Tool{Name: "session_list", Title: "List terminal sessions", Toolset: "sessions",
			Description: "List the terminal sessions on machines: name, state and last activity. pb mcp on the person's computer also gives what runs in each, its title, folder and how many are attached; a hosted server cannot, as only the machine knows."},
			map[string][]string{"state": {"running", "closed", "unavailable"}}, nil,
			func(ctx context.Context, c *Caller, in struct {
				Workspace
				Machines []string `json:"machines" jsonschema:"machine names or IDs, up to 10"`
				State    string   `json:"state,omitempty" jsonschema:"default: sessions that are not closed"`
			}) (any, error) {
				if len(in.Machines) == 0 || len(in.Machines) > 10 {
					return nil, errors.New("name 1 to 10 machines")
				}
				machines, err := c.machines(ctx, in.Machines)
				if err != nil {
					return nil, err
				}
				var page Page
				var open []string
				for _, machine := range machines {
					sessions, err := c.sessions(ctx, text(machine, "id"), in.State)
					if err != nil {
						return nil, err
					}
					for _, s := range sessions {
						item := pick(s, "id", "name", "state", "is_default", "last_active_at")
						item["machine"] = text(machine, "alias")
						page.Items = append(page.Items, item)
						if text(s, "state") == "running" {
							open = append(open, text(s, "id"))
						}
					}
				}
				if c.TerminalDetails != nil && len(open) > 0 {
					details := c.TerminalDetails(ctx, open)
					for _, item := range page.Items {
						if shown, ok := details[text(item, "id")]; ok {
							describeSession(item, shown)
						}
					}
				}
				return page, nil
			}),
		New(Tool{Name: "session_close", Title: "Close a terminal session", Toolset: "sessions", Kind: Destroy, Idempotent: true, Scope: connectScope,
			Description: "Close a terminal session and end the programs running in it. Needs the person's approval."}, nil,
			func(in sessionInput, names Names) string {
				return "Close " + names.session(in) + " and end every program running in it."
			},
			func(ctx context.Context, c *Caller, in sessionInput) (any, error) {
				machine, err := c.machine(ctx, in.Machine)
				if err != nil {
					return nil, err
				}
				sessions, err := c.sessions(ctx, text(machine, "id"), "")
				if err != nil {
					return nil, err
				}
				session, err := openSession(sessions, in.Session)
				if err != nil {
					return nil, fmt.Errorf("%w on %s; session_list shows them", err, in.Machine)
				}
				var result json.RawMessage
				err = c.send(ctx, Request{Method: http.MethodPost, Path: Path("machines", text(machine, "id"), "terminal-sessions", text(session, "id"), "close")}, &result)
				return result, err
			}),
	}
}

// openSession is the open session with this ID, or the only one with this name.
func openSession(sessions []row, wanted string) (row, error) {
	var named []row
	for _, session := range sessions {
		if text(session, "id") == wanted {
			return session, nil
		}
		if strings.EqualFold(text(session, "name"), wanted) {
			named = append(named, session)
		}
	}
	switch len(named) {
	case 0:
		return nil, fmt.Errorf("there is no open session %q", wanted)
	case 1:
		return named[0], nil
	}
	return nil, fmt.Errorf("%d sessions are called %q; use the ID", len(named), wanted)
}

func describeSession(item row, shown terminaldetails.Session) {
	for name, value := range map[string]string{"title": shown.Title, "current_directory": shown.CurrentDirectory, "foreground_process": shown.ForegroundProcess} {
		if value != "" {
			item[name] = value
		}
	}
	if shown.Participants != nil {
		item["attached_count"] = len(*shown.Participants)
	}
}

func (c *Caller) sessions(ctx context.Context, machineID, state string) ([]row, error) {
	query := url.Values{"limit": {"200"}}
	if state != "" {
		query.Set("state", state)
	}
	if state == "closed" {
		query.Set("closed", "true")
	}
	var page struct {
		Items []row `json:"items"`
	}
	err := c.get(ctx, &page, query, "machines", machineID, "terminal-sessions")
	return page.Items, err
}
