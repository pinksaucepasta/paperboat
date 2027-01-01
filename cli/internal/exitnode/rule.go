package exitnode

import (
	"net/netip"
	"slices"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// Rule is the exit node as the daemon's LAN route table sees it (lanroute.ExitRule), set once at
// start. It reads this OS user's selection on every use. While a machine is selected its traffic is
// routed to it even when that machine is offline or no longer offered: the route table then refuses
// each request, so nothing falls back to a direct connection unseen.
type Rule struct {
	path   string
	local  func() ([]netip.Prefix, bool)
	report func(Status)

	mu       sync.Mutex
	observed bool
	allowed  map[string][]string // the workspaces that offer each machine
	online   map[string]bool
	nodes    []localapi.ExitNode
	domain   string
	known    Selection // the last selection read
	on, read bool
	last     State
	lastID   string
}

// NewRule reads the selection at path; local lists this computer's networks (lanroute.LocalPrefixes;
// false when they cannot be read: then every request is refused); report
// hears every change of state (the daemon logs it).
func NewRule(path string, local func() ([]netip.Prefix, bool), report func(Status)) *Rule {
	return &Rule{path: path, local: local, report: report}
}

// Observe takes what the latest reconcile saw: machine presence, the viewer snapshot's exit_node flags and the
// local access domain (names under it are Paperboat's own and never go through the exit). changed is whether other
// machines may be used now than before (or under other names).
func (r *Rule) Observe(machines []api.UserMachine, services []api.MachineServicesMachine, domain string) (changed bool) {
	online := make(map[string]bool, len(machines))
	for _, machine := range machines {
		online[machine.ID] = machine.Online
	}
	var nodes []localapi.ExitNode
	for _, item := range services {
		if item.ExitNode {
			nodes = append(nodes, localapi.ExitNode{ID: item.MachineID, Name: item.Alias, Online: online[item.MachineID], Workspaces: item.ExitWorkspaces})
		}
	}
	r.mu.Lock()
	changed = !slices.EqualFunc(r.nodes, nodes, func(a, b localapi.ExitNode) bool {
		return a.ID == b.ID && a.Name == b.Name && slices.Equal(a.Workspaces, b.Workspaces)
	})
	r.observed, r.online, r.domain, r.allowed, r.nodes = true, online, domain, offered(services), nodes
	r.mu.Unlock()
	r.current()
	return changed
}

// Nodes are the machines this account may use as exit node, as last observed, for the menu bar app.
func (r *Rule) Nodes() []localapi.ExitNode {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.nodes)
}

func offered(services []api.MachineServicesMachine) map[string][]string {
	allowed := map[string][]string{}
	for _, item := range services {
		if item.ExitNode {
			allowed[item.MachineID] = item.ExitWorkspaces
		}
	}
	return allowed
}

// current evaluates the selection now and reports a change of state.
func (r *Rule) current() (selection Selection, selected bool, status Status, own []string) {
	selection, selected, err := Load(r.path)
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case err == nil:
		r.known, r.on, r.read = selection, selected, true
	case r.read:
		selection, selected = r.known, r.on
	default: // someone may have chosen an exit node: refuse, never go direct unseen. pb exit status names the repair
		selection, selected = Selection{}, true
	}
	status = Evaluate(selection, selected, slices.Contains(r.allowed[selection.MachineID], selection.Workspace), r.online[selection.MachineID])
	if r.observed && (status.State != r.last || status.MachineID != r.lastID) {
		r.last, r.lastID = status.State, status.MachineID
		if r.report != nil {
			r.report(status)
		}
	}
	return selection, selected, status, append([]string{r.domain}, selection.Direct...)
}

// Selected is the selected exit machine and the workspace it was chosen in, else "".
func (r *Rule) Selected() (machine, workspace string) {
	selection, selected, _, _ := r.current()
	if !selected {
		return "", ""
	}
	return selection.MachineID, selection.Workspace
}

// Unusable is why the selected exit carries nothing now, or nil. Before the first list from the server it is nil: the
// server answers each request then.
func (r *Rule) Unusable() error {
	_, selected, status, _ := r.current()
	r.mu.Lock()
	observed := r.observed
	r.mu.Unlock()
	switch {
	case selected && status.MachineID == "":
		return lanroute.ErrNoAccess
	case !selected || !observed:
		return nil
	case status.State == Offline:
		return lanroute.ErrOffline
	case status.State == NotAllowed:
		return lanroute.ErrNoAccess
	}
	return nil
}

// Routes reports whether host (lowercased, no trailing dot) belongs to the selected exit node.
func (r *Rule) Routes(host string) bool {
	_, selected, _, own := r.current()
	local, known := r.local()
	return known && selected && !Excluded(host, local, own)
}

// Direct is Paperboat's own hosts (Selection.Direct).
func (r *Rule) Direct() []string {
	selection, _, _, _ := r.current()
	return selection.Direct
}

// Off reports that no exit node is selected and host is one it would take. Only the user's own pb exit off (or sign-out)
// makes it true: an exit node that is offline or withdrawn stays selected, and a selection that cannot be read counts as one.
func (r *Rule) Off(host string) bool {
	if _, selected, err := Load(r.path); err != nil || selected {
		return false
	}
	_, _, _, own := r.current()
	local, known := r.local()
	return known && !Excluded(host, local, own)
}

// PAC is the exit statements for the one PAC, "" while no exit node is selected. When this computer's networks cannot
// be read it still sends everything public to the proxy, which then refuses (Routes).
func (r *Rule) PAC() string {
	_, selected, _, own := r.current()
	if !selected {
		return ""
	}
	local, _ := r.local()
	return pacRules(local, own)
}
