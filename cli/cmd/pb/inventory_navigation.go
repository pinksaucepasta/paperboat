package main

import (
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/spf13/cobra"
	"net/url"
	"strconv"
	"strings"
)

func inventoryFilterFlags(command *cobra.Command) {
	command.Flags().String("q", "", "filter by resource name or ID")
	command.Flags().String("state", "", "filter by resource state")
	command.Flags().String("owner", "", "filter owner: mine, shared, or an authorized account ID")
}
func inventoryFilters(command *cobra.Command) url.Values {
	values := url.Values{}
	for _, key := range []string{"q", "state", "owner"} {
		value, _ := command.Flags().GetString(key)
		if value != "" {
			values.Set(key, value)
		}
	}
	if flag := command.Flags().Lookup("closed"); flag != nil && flag.Changed {
		values.Set("closed", flag.Value.String())
	}
	return values
}
func writeInventoryContinuation(command *cobra.Command, operands []string, cursor string, limit int) error {
	if cursor == "" {
		return nil
	}
	args := append([]string{}, operands...)
	args = append(args, "--cursor", cursor, "--limit", strconv.Itoa(limit))
	for _, key := range []string{"q", "state", "owner"} {
		if value := inventoryFilters(command).Get(key); value != "" {
			args = append(args, "--"+key, value)
		}
	}
	if all, _ := command.Flags().GetBool("all"); all {
		args = append(args, "--all")
	}
	_, err := fmt.Fprintf(command.OutOrStdout(), "Next page: %s %s\n", command.CommandPath(), formatPreferenceArgs(args))
	return err
}

func commandInventoryFilters(ctx *command.Context) url.Values {
	if selected, ok := ctx.Context.Value(confirmationCommandKey{}).(*cobra.Command); ok {
		return inventoryFilters(selected)
	}
	return nil
}

// homeDoctorDetail is one check in full, with what to do when it is not right.
func homeDoctorDetail(choice selector.Item) string {
	next := ""
	switch choice.ID {
	case "setup", "identity", "credential":
		next = "If this is not right, run pb setup to add this computer again."
	case "inbox":
		next = "Received files are saved here. Choose another folder with pb inbox set FOLDER."
	case "runtime", "workloads":
		next = "If it is not ready, choose Repair this computer in Diagnostics, or run pb doctor --repair."
	case "auth":
		next = "Sign in again or switch account in Settings, Account."
	case "backend":
		next = "Check this computer's network. The server address is in Settings, Advanced."
	}
	return strings.TrimSpace(choice.Description+"\n\n"+next) + "\n\nEverything pb checks: pb doctor"
}
