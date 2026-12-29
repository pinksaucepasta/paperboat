package tray

import (
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// exitNodes are the machines the active workspace offers this account as exit node, online ones first, then by name.
func exitNodes(s State) []localapi.ExitNode {
	if s.Snapshot.Account == nil {
		return nil
	}
	active := slices.IndexFunc(s.Workspace, func(w Workspace) bool { return w.Active })
	if active < 0 {
		return nil
	}
	nodes := slices.Clone(s.Snapshot.Account.ExitNodes)
	nodes = slices.DeleteFunc(nodes, func(node localapi.ExitNode) bool { return !slices.Contains(node.Workspaces, s.Workspace[active].ID) })
	sort.SliceStable(nodes, func(i, j int) bool {
		if nodes[i].Online != nodes[j].Online {
			return nodes[i].Online
		}
		return strings.ToLower(nodes[i].Name) < strings.ToLower(nodes[j].Name)
	})
	return nodes
}

// exitStatus is the choice evaluated as pb exit status does it (exitnode.Evaluate). Off while Paperboat does not run
// for this account: the system proxy is put back then. Before the daemon has read the account the choice counts as
// usable, as the daemon itself treats it (exitnode.Rule.Unusable).
func exitStatus(s State) exitnode.Status {
	selection, selected := s.Exit.Selection, s.Exit.Selected && s.Service == ServiceReady && s.SignedIn && s.Controls
	allowed, online := s.Snapshot.Account == nil, s.Snapshot.Account == nil
	if s.Snapshot.Account != nil {
		for _, node := range s.Snapshot.Account.ExitNodes { // it stays in use when another workspace becomes the active one
			if node.ID == selection.MachineID && slices.Contains(node.Workspaces, selection.Workspace) {
				selection.Alias, allowed, online = node.Name, true, node.Online
			}
		}
	}
	return exitnode.Evaluate(selection, selected, allowed, online)
}

// exitUnused: an exit node is chosen, but this computer's system proxy is not Paperboat's, so web browsing neither goes
// through it nor is blocked with it.
func exitUnused(s State) bool {
	return exitStatus(s).MachineID != "" && s.Exit.Browser != string(privateproxyconfig.BrowserPaperboat)
}

// exitBlocked: web browsing is refused, because the chosen exit node carries nothing.
func exitBlocked(s State) bool {
	state := exitStatus(s).State
	return (state == exitnode.Offline || state == exitnode.NotAllowed) && !exitUnused(s)
}

// ExitUse is the exit node web browsing goes through, by machine ID ("" none, or not known yet) and, once that one
// carries nothing, the notice of it.
func ExitUse(s State) (machine, lost string) {
	status := exitStatus(s)
	switch {
	case s.Snapshot.Account == nil || status.MachineID == "" || exitUnused(s):
		return "", ""
	case exitBlocked(s):
		return status.MachineID, exitWarning(s).Title + ". Choose another exit node or None in the Paperboat menu."
	}
	return status.MachineID, ""
}

// exitName is a machine's name short enough for a menu row and Windows' 127-character tooltip.
func exitName(name string) string { return shorten(name, 40) }

func exitTooltip(s State) string {
	status := exitStatus(s)
	name := exitName(status.Machine)
	switch {
	case status.State == exitnode.Off:
		return ""
	case exitUnused(s):
		return ", exit node " + name + " not used for web browsing"
	case status.State == exitnode.Active:
		return ", exit node " + name
	case status.State == exitnode.Offline:
		return ", web browsing blocked: exit node " + name + " is offline"
	case name == "": // a selection file pb cannot read
		return ", web browsing blocked: the exit node choice can't be read"
	}
	return ", web browsing blocked: exit node " + name + " can't be used"
}

// exitWarning is the row under the status while the chosen exit node carries no web browsing; a zero Item otherwise.
func exitWarning(s State) Item {
	status := exitStatus(s)
	name := exitName(status.Machine)
	item := Item{Disabled: true}
	switch {
	case status.State == exitnode.Off:
		return Item{}
	case exitUnused(s):
		item.Title, item.Tooltip = "Web browsing doesn't go through "+name, status.OnThisComputer(s.Exit.Browser, "").Line
	case status.State == exitnode.Active:
		return Item{}
	case status.State == exitnode.Offline:
		item.Title = "Web browsing is blocked: exit node " + name + " is offline"
	case name == "":
		item.Title = "Web browsing is blocked: the exit node choice can't be read"
	default:
		item.Title = "Web browsing is blocked: you may no longer use exit node " + name
	}
	return item
}

// exitNodeItem is the "Exit Node" submenu: None and the machines this account may use, the chosen one checked.
func exitNodeItem(s State) Item {
	status, nodes := exitStatus(s), exitNodes(s)
	item := Item{Title: "Exit Node: None"}
	if status.State != exitnode.Off {
		item.Title = "Exit Node: " + exitName(status.Machine)
		if status.Machine == "" {
			item.Title = "Exit Node"
		}
	}
	if exitBlocked(s) {
		item.Title += " (blocked)"
		item.Children = append(item.Children, Item{Title: "Web browsing is blocked, not sent directly. Choose None to use your own network.", Disabled: true}, sep())
	}
	item.Children = append(item.Children, Item{ID: ActionExitNode + ":", Title: "None", Checkbox: true, Checked: status.State == exitnode.Off}, sep())
	row := func(name, id, why string, chosen bool) {
		child := Item{ID: ActionExitNode + ":" + id, Title: exitName(name), Checkbox: true, Checked: chosen}
		if why != "" {
			child.ID, child.Title, child.Disabled = "", child.Title+" ("+why+")", true
		}
		item.Children = append(item.Children, child)
	}
	chosenShown := status.MachineID == ""
	for i, node := range nodes {
		if i == MaxMachines {
			break
		}
		why := ""
		if !node.Online {
			why = "offline"
		}
		chosen := node.ID == status.MachineID
		chosenShown = chosenShown || chosen
		row(node.Name, node.ID, why, chosen)
	}
	if !chosenShown { // offered by another workspace, or not any more
		row(status.Machine, status.MachineID, map[exitnode.State]string{exitnode.Offline: "offline", exitnode.NotAllowed: "no longer available"}[status.State], true)
	}
	switch {
	case len(nodes) > MaxMachines:
		item.Children = append(item.Children, Item{Title: strconv.Itoa(len(nodes)-MaxMachines) + " more machines are not shown", Disabled: true})
	case s.Snapshot.Account == nil && chosenShown:
		item.Children = append(item.Children, Item{Title: "Loading…", Disabled: true})
	case len(nodes) == 0 && chosenShown:
		item.Children = append(item.Children, Item{Title: "No machine you may use is offered as an exit node", Disabled: true})
	}
	return item
}
