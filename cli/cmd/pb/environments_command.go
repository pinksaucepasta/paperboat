package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// environmentsCobraCommand declares `pb environments`: the interactive picker on a
// terminal, a table or JSON otherwise.
func environmentsCobraCommand() *cobra.Command {
	environments := &cobra.Command{Use: "environments", Short: "List enrolled machines available to this account", Args: commandArgs(cobra.NoArgs), RunE: func(command *cobra.Command, args []string) error {
		jsonOutput, _ := command.Flags().GetBool("json")
		if !jsonOutput && term.IsTerminal(int(os.Stdin.Fd())) {
			return machinesMenu(command, newHomeData(command, inventoryFilters(command), true))
		}
		return actionRun(environmentsList)(command, args)
	}}
	environments.Flags().Bool("json", false, "print JSON")
	inventoryFilterFlags(environments)
	addListPaging(environments)
	return environments
}

func environmentsList(c *command.Context) error {
	client, err := backendClient(c)
	if err != nil {
		return err
	}
	maxItems, err := commandListPagingMax(c)
	if err != nil {
		return err
	}
	machines, total, err := client.ListUserMachinesPage(c.Context, commandInventoryFilters(c), maxItems)
	if err != nil {
		return err
	}
	listed := len(machines)
	machines = slices.DeleteFunc(machines, func(m api.UserMachine) bool { return m.Phone != nil })
	total -= listed - len(machines)
	if c.Bool("json") {
		return json.NewEncoder(c.Writer).Encode(map[string]any{"machines": machines, "total": total})
	}
	defer writeListFooter(c.ErrWriter, len(machines), total, "machines")
	w := tabwriter.NewWriter(c.Writer, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tSTATE\tPLATFORM\tID")
	for _, machine := range machines {
		state := machine.State
		if machine.Online && state == "" {
			state = "online"
		}
		platform := strings.Trim(strings.Join([]string{machine.Platform, machine.Architecture}, "/"), "/")
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", machine.Alias, state, platform, machine.ID)
	}
	return w.Flush()
}
