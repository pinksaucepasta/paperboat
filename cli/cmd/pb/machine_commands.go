package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"

	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/shared/machinename"
	"github.com/spf13/cobra"
	"golang.org/x/term"
	"os"
	"strings"
	"text/tabwriter"
	"time"
)

func userMachineCobraCommand() *cobra.Command {
	machine := &cobra.Command{Use: "machine", Short: "List, add, rename and remove machines", Args: commandArgs(cobra.NoArgs), RunE: func(command *cobra.Command, _ []string) error {
		if term.IsTerminal(int(os.Stdin.Fd())) {
			return actionHomeMachines(command)
		}
		return command.Help()
	}}
	add := machineEnrollmentCommand()
	list := machineListCommand()
	rename := machineRenameCommand()
	revoke := machineRevokeCommand()
	availability := machineAvailabilityCommand()
	machine.AddCommand(add, list, rename, revoke, availability, machineTagCommand())
	return machine
}

func machineListCommand() *cobra.Command {
	list := &cobra.Command{Use: "list", Short: "List enrolled machines", Args: commandArgs(cobra.NoArgs), RunE: func(command *cobra.Command, args []string) error {
		ctx := actionContext(command, args)
		client, err := backendClient(ctx)
		if err != nil {
			return err
		}
		maxItems, err := listPagingMax(command)
		if err != nil {
			return err
		}
		// The server filters by one tag; each further --tag narrows that set here, which reads up to the --all
		// bound and reports the matches.
		tags, _ := command.Flags().GetStringArray("tag")
		if _, err := machineTagFilter(command, nil); err != nil {
			return err
		}
		filters, read := inventoryFilters(command), maxItems
		if len(tags) > 0 {
			filters.Set("tag", strings.TrimPrefix(tags[0], "tag:"))
		}
		if len(tags) > 1 {
			read = maxListAll()
		}
		jsonOutput, _ := command.Flags().GetBool("json")
		machines, total, err := listMachinesPage(ctx.Context, client, filters, read)
		lastKnown := false
		if err != nil {
			// Rows for a person only: --json is the server's record, which the service does not hold in full.
			if api.Unreachable(err) && ctx.Context.Err() == nil && len(filters) == 0 && !jsonOutput {
				machines, _, lastKnown = knownMachines(ctx.Context)
			}
			if !lastKnown {
				return friendlyCommandError(err)
			}
			total = len(machines)
			machines = machines[:min(total, maxItems)]
			fmt.Fprintln(command.ErrOrStderr(), "Couldn't refresh; showing the last known state. Phones are not listed.")
		}
		if len(tags) > 1 {
			if machines, err = machineTagFilter(command, machines); err != nil {
				return err
			}
			total = len(machines)
			if len(machines) > maxItems {
				machines = machines[:maxItems]
			}
		}
		if jsonOutput {
			return json.NewEncoder(command.OutOrStdout()).Encode(map[string]any{"version": "1", "machines": machines, "total": total})
		}
		defer writeListFooter(command.ErrOrStderr(), len(machines), total, "machines")
		writer := tabwriter.NewWriter(command.OutOrStdout(), 0, 4, 2, ' ', 0)
		fmt.Fprintln(writer, "NAME\tSTATE\tSYSTEM\tOWNER\tTAGS\tID\tYOU MAY")
		for _, item := range machines {
			state := machineListState(item)
			if lastKnown && item.Online {
				state = "was online"
			}
			ownership := item.Ownership
			if item.OwnerTeamID != "" {
				ownership = "team:" + item.OwnerTeamID
			}
			permissions := strings.Join(item.Permissions, ",")
			if item.CanManage {
				permissions = strings.Trim(permissions+",manage", ",")
			}
			if item.Reach != nil {
				permissions = item.Reach.String()
			}
			if permissions == "" {
				permissions = "none"
			}
			tags := strings.Join(item.Tags, ",")
			if tags == "" {
				tags = "-"
			}
			fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", item.Alias, state, firstNonEmpty(platformLabel(item.Platform), "-"), ownership, tags, item.ID, permissions)
		}
		return writer.Flush()
	}}
	list.Flags().Bool("json", false, "print JSON")
	list.Flags().StringArray("tag", nil, "only machines with this tag (repeat for several)")
	inventoryFilterFlags(list)
	addListPaging(list)
	return list
}

// knownOutageAsk is how long pb ls asks a server the running service already found unreachable.
const knownOutageAsk = 3 * time.Second

// listMachinesPage always asks the server: a machine that vanished without a goodbye moves no event, so the running
// service can hold it as online for minutes, and it holds no phones.
func listMachinesPage(ctx context.Context, client *api.Client, filters url.Values, read int) ([]api.UserMachine, int, error) {
	if daemonReportsControlPlaneUnavailable(ctx) {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, knownOutageAsk)
		defer cancel()
	}
	return client.ListUserMachinesPage(ctx, filters, read)
}

func machineRenameCommand() *cobra.Command {
	rename := &cobra.Command{Use: "rename <machine> <name>", Short: "Rename a machine", Args: commandArgs(cobra.ExactArgs(2)), RunE: func(command *cobra.Command, args []string) error {
		if strings.TrimSpace(args[1]) == "" {
			return localArgumentError("the new machine name is empty")
		}
		newName := machinename.Sanitize(args[1]) // like Tailscale: any name is accepted; the assigned name is echoed
		ctx := actionContext(command, args)
		client, err := backendClient(ctx)
		if err != nil {
			return err
		}
		machine, err := resolveMachineOrPhone(ctx.Context, client, args[0])
		if err != nil {
			return friendlyCommandError(err)
		}
		jsonOutput, _ := command.Flags().GetBool("json")
		if !jsonOutput {
			fmt.Fprintf(command.ErrOrStderr(), "Machine: %s (%s)\n", machine.Alias, machine.ID)
		}
		var updated api.UserMachine
		if machine.Phone != nil {
			updated, err = client.RenamePhone(ctx.Context, machine.ID, args[1])
		} else {
			updated, err = client.RenameUserMachine(ctx.Context, machine.ID, newName)
		}
		if err != nil {
			return friendlyCommandError(err)
		}
		_ = refreshLocalInventory(ctx.Context) // best effort: the rename is done; this only lets `pb status <new name>` resolve at once
		if jsonOutput {
			return json.NewEncoder(command.OutOrStdout()).Encode(map[string]any{"version": "1", "machine": updated, "outcome": "renamed"})
		}
		fmt.Fprintf(command.OutOrStdout(), "Renamed machine %s to %s (%s).\n", machine.Alias, updated.Alias, updated.ID)
		return nil
	}}
	rename.Flags().Bool("json", false, "print JSON")
	return rename
}

func machineRevokeCommand() *cobra.Command {
	revoke := &cobra.Command{Use: "revoke <machine>", Short: "Disconnect and revoke a machine", Args: commandArgs(cobra.ExactArgs(1)), RunE: func(cobraCommand *cobra.Command, args []string) error {
		ctx := actionContext(cobraCommand, args)
		client, err := backendClient(ctx)
		if err != nil {
			return err
		}
		jsonOutput, _ := cobraCommand.Flags().GetBool("json")
		target, err := resolveMachineOrPhone(ctx.Context, client, args[0])
		if errors.Is(err, resolver.ErrMachineNotFound) {
			// A disconnected machine is no longer listed by default, yet revoking it again is done, not a
			// failure (test-ha/hb, round 26 reported operation_failed/local_io).
			if machine, found := findDisconnectedMachine(ctx.Context, client, args[0]); found {
				return reportMachineRevoked(cobraCommand, jsonOutput, machine.ID, machine.Alias, "already_disconnected")
			}
		}
		if err != nil {
			return friendlyCommandError(err)
		}
		userMachineID, alias := target.ID, target.Alias
		if err := confirmMutation(cobraCommand, "machine-revoke:"+userMachineID, fmt.Sprintf("Revoke machine %s (%s)? Its enrollment and credentials will lose authority.", alias, userMachineID)); err != nil {
			return err
		}
		if target.Phone != nil {
			err = client.DeleteUserMachine(ctx.Context, userMachineID) // signs the phone out and drops what waits for it
		} else {
			err = client.DisconnectUserMachine(ctx.Context, userMachineID)
		}
		if err != nil {
			return friendlyCommandError(err)
		}
		return reportMachineRevoked(cobraCommand, jsonOutput, userMachineID, alias, "confirmed")
	}}
	addYesFlag(revoke)
	revoke.Flags().Bool("json", false, "print JSON")
	return revoke
}

func machineAvailabilityCommand() *cobra.Command {
	availability := &cobra.Command{Use: "availability <machine>", Short: "Set machine sleep availability", Args: commandArgs(cobra.ExactArgs(1)), RunE: func(command *cobra.Command, args []string) error {
		modeFlag, _ := command.Flags().GetString("mode")
		mode := strings.ReplaceAll(strings.TrimSpace(modeFlag), "-", "_")
		if mode != "allow_sleep" && mode != "keep_awake" {
			return localArgumentError("availability --mode must be allow-sleep or keep-awake")
		}
		ctx := actionContext(command, args)
		client, err := backendClient(ctx)
		if err != nil {
			return err
		}
		machine, err := resolveUserMachine(ctx.Context, client, args[0])
		if err != nil {
			return friendlyCommandError(err)
		}
		if mode == "keep_awake" {
			fmt.Fprintf(command.ErrOrStderr(), "Note: %s stays awake while idle, which can use more battery and keep a closed-lid machine awake.\n", machine.Alias)
		}
		jsonOutput, _ := command.Flags().GetBool("json")
		if !jsonOutput {
			fmt.Fprintf(command.ErrOrStderr(), "Machine: %s (%s)\n", machine.Alias, machine.ID)
		}
		policy, err := client.SetUserMachineAvailability(ctx.Context, machine.ID, mode, newIdempotencyKey(), machine.Availability.DesiredVersion)
		if err != nil {
			return friendlyCommandError(err)
		}
		policy = waitForAvailabilityObservation(ctx.Context, client, machine.ID, policy, 5*time.Second)
		outcome := "pending"
		if policy.Status == "applied" && policy.ObservedVersion == policy.DesiredVersion && policy.ObservedMode == policy.DesiredMode {
			outcome = "applied"
		}
		if jsonOutput {
			return json.NewEncoder(command.OutOrStdout()).Encode(map[string]any{"version": "1", "machine": map[string]string{"id": machine.ID, "alias": machine.Alias}, "availability": policy, "outcome": outcome, "retry": "automatic"})
		}
		if outcome == "applied" {
			fmt.Fprintf(command.OutOrStdout(), "Availability %s applied to %s.\n", strings.ReplaceAll(mode, "_", "-"), machine.Alias)
		} else {
			fmt.Fprintf(command.OutOrStdout(), "Availability %s saved for %s; application is durably %s.\n", strings.ReplaceAll(mode, "_", "-"), machine.Alias, policy.Status)
		}
		return nil
	}}
	availability.Flags().String("mode", "", "availability mode: allow-sleep or keep-awake")
	availability.Flags().Bool("json", false, "print JSON")
	return availability
}

// findDisconnectedMachine looks requested up, by exact ID or name, among the machines already disconnected.
func findDisconnectedMachine(ctx context.Context, client *api.Client, requested string) (api.UserMachine, bool) {
	machines, err := client.ListUserMachinesFiltered(ctx, url.Values{"q": {requested}, "state": {"disconnected"}})
	if err != nil {
		return api.UserMachine{}, false
	}
	machine, err := resolveUserMachineIn(machines, requested)
	return machine, err == nil
}

func reportMachineRevoked(command *cobra.Command, jsonOutput bool, id, alias, outcome string) error {
	if jsonOutput {
		return json.NewEncoder(command.OutOrStdout()).Encode(map[string]any{"version": "1", "machine": map[string]string{"id": id, "alias": alias, "state": "disconnected"}, "outcome": outcome, "retry": "not_required"})
	}
	if outcome == "already_disconnected" {
		fmt.Fprintf(command.OutOrStdout(), "Machine %s (%s) is already disconnected.\n", alias, id)
		return nil
	}
	fmt.Fprintf(command.OutOrStdout(), "Disconnected machine %s (%s).\nIf this machine was lost or compromised, rotate ENV keys.\n", alias, id)
	return nil
}
