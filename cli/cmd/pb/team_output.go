package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/spf13/cobra"
)

// writeColumns prints what fill writes as aligned columns, in one write.
func writeColumns(out io.Writer, fill func(w io.Writer)) error {
	var text bytes.Buffer
	w := tabwriter.NewWriter(&text, 0, 4, 2, ' ', 0)
	fill(w)
	if err := w.Flush(); err != nil {
		return err
	}
	_, err := text.WriteTo(out)
	return err
}

func writeTeamList(out io.Writer, teams []api.Team) error {
	if len(teams) == 0 {
		_, err := fmt.Fprintln(out, "You are not in a team. Create one with `pb team create NAME`, or see `pb team invitations`.")
		return err
	}
	return writeColumns(out, func(w io.Writer) {
		fmt.Fprintln(w, "TEAM\tNAME\tYOUR ROLE\tMEMBERS\tMACHINES\tSTATE")
		for _, team := range teams {
			fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%s\n", team.TeamID, firstNonEmpty(team.Name, team.TeamID), firstNonEmpty(team.MyRole, "member"), team.MemberCount, team.MachineCount, teamState(team))
		}
	})
}

func writeTeamInvitations(out io.Writer, items []api.TeamInvitation) error {
	return writeColumns(out, func(w io.Writer) {
		fmt.Fprintln(w, "INVITATION\tTEAM\tFOR\tFROM\tSTATE\tEXPIRES")
		for _, item := range items {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", item.InvitationID, item.TeamID, teamInvitationRecipient(item), firstNonEmpty(item.CreatedByEmail, "-"), teamInvitationState(item), relativeTimestamp(item.ExpiresAt))
		}
	})
}

func teamState(team api.Team) string {
	switch {
	case team.Deleted:
		return "deleted"
	case team.Suspended:
		return "suspended"
	}
	return "active"
}

// teamMemberNames names each member by email (or display name, or ID) for the lists that carry only account IDs.
func teamMemberNames(team api.Team) func(account string) string {
	names := map[string]string{}
	for _, member := range team.Members {
		names[member.AccountID] = firstNonEmpty(member.Email, member.DisplayName)
	}
	return func(account string) string { return firstNonEmpty(names[account], account) }
}

func writeTeamOutput(c *cobra.Command, jsonOutput bool, team api.Team) error {
	if jsonOutput {
		return json.NewEncoder(c.OutOrStdout()).Encode(team)
	}
	name := teamMemberNames(team)
	return writeColumns(c.OutOrStdout(), func(w io.Writer) {
		fmt.Fprintf(w, "Team:\t%s\n", team.TeamID)
		if team.Name != "" && team.Name != team.TeamID {
			fmt.Fprintf(w, "Name:\t%s\n", team.Name)
		}
		fmt.Fprintf(w, "Owner:\t%s\nState:\t%s\nGeneration:\t%d\n", name(team.OwnerAccount), teamState(team), team.Generation)
		if team.ENVStatus != "" {
			fmt.Fprintf(w, "Environment variables:\t%s\n", team.ENVStatus)
		}
		writeTeamMembers(w, team)
		writeTeamMachines(w, team, name)
		writeTeamGrants(w, team, name)
	})
}

func writeTeamMembers(w io.Writer, team api.Team) {
	// A team write answers with the member count and only the caller's row; pb team get pages every member.
	if len(team.Members) < team.MemberCount {
		fmt.Fprintf(w, "Members:\t%d (pb team get %s lists them)\n", team.MemberCount, team.TeamID)
		return
	}
	header := "\nMEMBER\tROLE\tNAME\tACCOUNT\n"
	for _, member := range team.Members {
		if member.Active {
			fmt.Fprintf(w, "%s%s\t%s\t%s\t%s\n", header, firstNonEmpty(member.Email, member.AccountID), member.Role, firstNonEmpty(member.DisplayName, "-"), member.AccountID)
			header = ""
		}
	}
}

func writeTeamMachines(w io.Writer, team api.Team, name func(string) string) {
	header := "\nMACHINE\tOWNER\tSTATE\tSHARED\tID\n"
	for _, machine := range team.Machines {
		owner := name(machine.OwnerAccount)
		if machine.OwnerTeamID != "" {
			owner = "the team"
		}
		state := machine.State
		if state == "active" {
			state = map[bool]string{true: "online", false: "offline"}[machine.Online]
		}
		shared := map[bool]string{true: "yes", false: "no"}[machine.Active]
		fmt.Fprintf(w, "%s%s\t%s\t%s\t%s\t%s\n", header, machine.Alias, owner, state, shared, machine.MachineID)
		header = ""
	}
}

func writeTeamGrants(w io.Writer, team api.Team, name func(string) string) {
	machines := map[string]string{}
	for _, machine := range team.Machines {
		machines[machine.MachineID] = machine.Alias
	}
	header := "\nPERMISSION ON\tWHO\tMAY\n"
	row := func(resource, who, may string) {
		fmt.Fprintf(w, "%s%s\t%s\t%s\n", header, resource, who, may)
		header = ""
	}
	for _, grant := range team.MachineGrants {
		if grant.Active {
			who := name(grant.AccountID)
			if grant.Audience == "all_members" {
				who = "all members"
			}
			row("machine "+firstNonEmpty(machines[grant.MachineID], grant.MachineID), who, strings.Join(grant.Capabilities, ", "))
		}
	}
	for _, grant := range team.Grants {
		if grant.Active {
			row(grant.ResourceKind+" "+grant.ResourceID, name(grant.AccountID), grant.Permission)
		}
	}
}
