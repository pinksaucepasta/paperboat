package main

import (
	"fmt"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/spf13/cobra"
)

func tunnelExtendCommand() *cobra.Command {
	command := tunnelCommand("extend <tunnel> --ttl <time>", "Move a durable tunnel's time limit to now plus --ttl", cobra.ExactArgs(1), func(command *cobra.Command, args []string) error {
		ttl, _ := command.Flags().GetDuration("ttl")
		if ttl <= 0 {
			return localArgumentError("--ttl is required and must be positive, for example --ttl 24h")
		}
		expires := time.Now().UTC().Add(ttl)
		out, err := patchTunnel(command, args[0], api.TunnelPatchInput{ExpiresAt: &expires})
		if err != nil {
			return err
		}
		return tunnelOutput(command, out, fmt.Sprintf("Tunnel %s now expires %s.", out.Tunnel.ID, expires.Format(time.RFC3339)))
	})
	command.Long = "Set a durable tunnel's expiry to the current time plus --ttl, on the tunnel's current resource version. Use it when `pb tunnel status` says the tunnel expired; the tunnel serves again once the change is applied."
	command.Flags().Duration("ttl", 0, "how long the link stays up from now, such as 24h")
	tunnelMutationWaitFlags(command)
	tunnelJSONFlag(command)
	return command
}
