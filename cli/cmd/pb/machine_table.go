package main

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// writeMachineTable prints one machine per line. A column that says nothing (no tags at all, one owner for every
// machine, full access everywhere) is left out, so the usual list fits a normal terminal; wide prints all of them. lastKnown rows come from the running service while
// the server is unreachable: an online machine is one that was online.
func writeMachineTable(out io.Writer, machines []api.UserMachine, wide, lastKnown bool) error {
	header := []string{"NAME", "STATE", "LAST SEEN", "SYSTEM", "OWNER", "TAGS", "YOU MAY"}
	oneOwner, noTags, fullAccess := true, true, true
	rows := make([][]string, 0, len(machines))
	for _, machine := range machines {
		oneOwner = oneOwner && machine.Ownership == machines[0].Ownership && machine.OwnerTeamID == machines[0].OwnerTeamID
		noTags = noTags && len(machine.Tags) == 0
		fullAccess = fullAccess && machine.CanManage
		owner := machine.Ownership
		if wide && machine.OwnerTeamID != "" {
			owner = "team:" + machine.OwnerTeamID
		}
		state, seen := machineListState(machine), relativeTime(machine.LastSeenAt)
		if machine.Online && lastKnown {
			state = "was online"
		} else if machine.Online {
			seen = "now"
		}
		rows = append(rows, []string{machine.Alias, state, seen, firstNonEmpty(machineSystemLabel(machine), "-"),
			firstNonEmpty(owner, "-"), firstNonEmpty(strings.Join(machine.Tags, ","), "-"), machineAccessLabel(machine, wide), machine.ID})
	}
	hidden := map[string]bool{"OWNER": oneOwner, "TAGS": noTags, "YOU MAY": fullAccess}
	if wide {
		header, hidden = append(header, "ID"), nil
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	for _, row := range slices.Insert(rows, 0, header) {
		cells := make([]string, 0, len(header))
		for index, name := range header {
			if !hidden[name] {
				cells = append(cells, row[index])
			}
		}
		fmt.Fprintln(w, strings.Join(cells, "\t"))
	}
	return w.Flush()
}

// machineAccessLabel is what the person may do on a machine, in words.
func machineAccessLabel(machine api.UserMachine, wide bool) string {
	switch {
	case machine.Reach != nil:
		return machine.Reach.String()
	case machine.CanManage && !wide:
		return "everything"
	}
	allowed := slices.Clone(machine.Permissions)
	if machine.CanManage {
		allowed = append(allowed, "manage")
	} else if machine.CanMaintain {
		allowed = append(allowed, "look after")
	}
	return firstNonEmpty(strings.ReplaceAll(strings.Join(allowed, ", "), "_", " "), "nothing")
}
