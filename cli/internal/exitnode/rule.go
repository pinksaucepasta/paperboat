package exitnode

import (
	"net/netip"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// Rule is the exit node as the daemon's LAN route table sees it (lanroute.ExitRule), set once at start. It
// reads this OS user's selection on every use, so pb exit use and off take effect at the next PAC poll, and
// routes only while the selected machine is offered to this user and online. Otherwise PAC is empty and
// Routes is false: nothing goes through an exit that cannot carry it, and nothing claims it does.
type Rule struct {
	path   string
	local  func() []netip.Prefix
	report func(Status)

	mu       sync.Mutex
	observed bool
	allowed  map[string]bool
	online   map[string]bool
	domain   string
	last     State
	lastID   string
}

// NewRule reads the selection at path; local lists this computer's networks (lanroute.LocalPrefixes); report
// hears every change of state (the daemon logs it).
func NewRule(path string, local func() []netip.Prefix, report func(Status)) *Rule {
	return &Rule{path: path, local: local, report: report}
}

// Observe takes what the latest reconcile saw: machine presence, the viewer snapshot's exit_node flags and the
// local access domain (names under it are Paperboat's own and never go through the exit).
func (r *Rule) Observe(machines []api.UserMachine, services []api.MachineServicesMachine, domain string) {
	online := make(map[string]bool, len(machines))
	for _, machine := range machines {
		online[machine.ID] = machine.Online
	}
	r.mu.Lock()
	r.observed, r.online, r.domain, r.allowed = true, online, domain, offered(services)
	r.mu.Unlock()
	r.current()
}

// ObserveServices takes a newer viewer snapshot between reconciles (an offer or policy change).
func (r *Rule) ObserveServices(services []api.MachineServicesMachine) {
	r.mu.Lock()
	r.allowed = offered(services)
	r.mu.Unlock()
	r.current()
}

func offered(services []api.MachineServicesMachine) map[string]bool {
	allowed := map[string]bool{}
	for _, item := range services {
		if item.ExitNode {
			allowed[item.MachineID] = true
		}
	}
	return allowed
}

// current evaluates the selection now and reports a change of state.
func (r *Rule) current() (Status, string) {
	selection, selected, err := Load(r.path)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil || !r.observed {
		// Unreadable selection or nothing seen yet: route nothing (pb exit status says why).
		selected = false
	}
	status := Evaluate(selection, selected, r.allowed[selection.MachineID], r.online[selection.MachineID])
	if r.observed && (status.State != r.last || status.MachineID != r.lastID) {
		r.last, r.lastID = status.State, status.MachineID
		if r.report != nil {
			r.report(status)
		}
	}
	return status, r.domain
}

// MachineID is the exit machine while it carries traffic, else "".
func (r *Rule) MachineID() string {
	status, _ := r.current()
	if status.State != Active {
		return ""
	}
	return status.MachineID
}

// Routes reports whether host (lowercased, no trailing dot) goes through the exit node now.
func (r *Rule) Routes(host string) bool {
	status, domain := r.current()
	return status.State == Active && !Excluded(host, r.local(), domain)
}

// PAC is the exit statements for the one PAC, "" while the exit carries nothing.
func (r *Rule) PAC() string {
	status, domain := r.current()
	if status.State != Active {
		return ""
	}
	return pacRules(r.local(), domain)
}
