package main

import (
	"errors"
	"strings"

	"github.com/spf13/cobra"
)

func tunnelCobraCommandV1() *cobra.Command {
	root := &cobra.Command{Use: "tunnel", Short: "Share a port on an address that stays the same", Args: cobra.NoArgs, RunE: func(command *cobra.Command, _ []string) error {
		if tunnelDependenciesOf(command.Context()).isTerminal(command) {
			return runShareScreen(command)
		}
		return command.Help()
	}, SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(tunnelCreateCommand(), tunnelListCommand(), tunnelShowCommand(), tunnelRenameCommand(), tunnelAddressCommand(), tunnelExtendCommand(), tunnelMakePermanentCommand())
	root.AddCommand(tunnelStatusCommand(), tunnelDoctorCommand(), tunnelLogsCommand())
	root.AddCommand(tunnelInspectCommand(), tunnelReplayCommand())
	for _, action := range []string{"pause", "resume", "delete"} {
		root.AddCommand(tunnelStateCommand(action))
	}
	root.AddCommand(tunnelRouteCommand(), tunnelDomainCommand())
	root.AddCommand(tunnelPolicyCommand(), ipRulesCommand(), linkAccessCommand(), accessKeyCommand())
	return root
}

func tunnelPageFlag(command *cobra.Command) {
	command.Flags().String("cursor", "", "continue a previous page")
	command.Flags().Int("limit", 100, "maximum results (1-200)")
}

func tunnelPageFlags(command *cobra.Command) (string, int, error) {
	cursor, _ := command.Flags().GetString("cursor")
	limit, _ := command.Flags().GetInt("limit")
	if limit < 1 || limit > 200 {
		return "", 0, errors.New("limit must be between 1 and 200")
	}
	if len(cursor) > 4096 || strings.ContainsAny(cursor, "\x00\r\n") {
		return "", 0, errors.New("cursor is invalid")
	}
	return cursor, limit, nil
}
