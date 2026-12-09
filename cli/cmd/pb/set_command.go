package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/spf13/cobra"
)

// setCommand is `pb set --user NAME`: an administrator hands this computer's Paperboat to another local account.
// paperboatd stops both children, gives user/ to the new account, records it and starts again (OpSetUser). The
// login user's pb re-runs itself with sudo/UAC; another account is told who uses Paperboat here.
func setCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "set --user NAME",
		Short: "Change which account uses Paperboat on this computer (administrator)",
		Args:  commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			user, _ := command.Flags().GetString("user")
			user = strings.TrimSpace(user)
			if user == "" {
				return localArgumentError("pb set needs --user NAME: the local account that uses Paperboat on this computer")
			}
			args, err := json.Marshal(adminapi.SetUserArgs{User: user})
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(command.Context(), 6*time.Minute)
			defer cancel()
			if _, err := adminDo(ctx, adminapi.Request{Op: adminapi.OpSetUser, Args: args}); err != nil {
				return err
			}
			if asJSON, _ := command.Flags().GetBool("json"); asJSON {
				return writeCLIJSON(command.OutOrStdout(), map[string]any{"login_user": user, "completed": true})
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "Paperboat on this computer is now used by %s.\n", user)
			return err
		},
	}
	command.Flags().String("user", "", "the local account that uses Paperboat on this computer")
	command.Flags().Bool("json", false, "print JSON")
	return command
}
