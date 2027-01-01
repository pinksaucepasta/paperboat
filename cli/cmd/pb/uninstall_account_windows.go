package main

import (
	"os"

	"github.com/spf13/cobra"
)

// runAccountStep runs the account step with the login user's own rights: the files are that account's to change, so an
// administrator's write must not follow what it planted.
var runAccountStep = func(command *cobra.Command) (output []byte, ran bool, err error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, true, err
	}
	args := []string{"uninstall", accountStepName}
	if path := configPathFlag(command); path != "" {
		args = append(args, "--config", path)
	}
	output, err = loginUserOutput(command.Context(), executable, args...)
	return output, true, err
}
