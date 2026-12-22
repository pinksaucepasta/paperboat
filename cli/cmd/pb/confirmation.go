package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/prompt"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

type confirmationCommandKey struct{}

// addYesFlag registers --yes on a destructive command. --confirm stays accepted as a hidden alias so older scripts keep working.
func addYesFlag(command *cobra.Command) {
	command.Flags().Bool("yes", false, "do not ask for confirmation")
	command.Flags().String("confirm", "", "deprecated alias for --yes")
	_ = command.Flags().MarkHidden("confirm")
}

func confirmMutation(command *cobra.Command, scope, impact string) error {
	return confirmMutationWithArgs(command, scope, impact, nil)
}

// confirmMutationWithArgs asks "<impact> [y/N]" on a terminal. --yes skips the question; without a terminal and without --yes
// the command fails and names --yes. scope and explicitArgs are kept for callers and are not used.
func confirmMutationWithArgs(command *cobra.Command, _, impact string, _ []string) error {
	return confirmOr(command, impact, confirmationNeeded)
}

const confirmationNeeded = "This changes resources and needs confirmation; run it again with --yes."

// confirmOr is confirmMutation with its own message for a run that cannot be asked.
func confirmOr(command *cobra.Command, impact, message string) error {
	if yes, _ := command.Flags().GetBool("yes"); yes {
		return nil
	}
	if legacy, _ := command.Flags().GetString("confirm"); legacy != "" {
		return nil
	}
	if ctx := command.Context(); ctx != nil && ctx.Value(homeInteractiveConfirmation{}) == true {
		confirmed, err := prompt.Confirm(prompt.ConfirmOptions{Context: command.Context(), Title: "Confirm change", Description: impact, Output: command.ErrOrStderr()})
		if err != nil {
			return err
		}
		if !confirmed {
			return prompt.ErrCanceled
		}
		return nil
	}
	input, ok := command.InOrStdin().(*os.File)
	if jsonOutputRequested(command) || !ok || !term.IsTerminal(int(input.Fd())) {
		return confirmationRequired(command, message)
	}
	fmt.Fprintf(command.ErrOrStderr(), "%s [y/N] ", impact)
	answer, _ := bufio.NewReader(input).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return nil
	}
	return prompt.ErrCanceled
}

// confirmationFailure is the outcome of a question that was not answered: without a terminal the command names --yes.
func confirmationFailure(command *cobra.Command, err error) error {
	if errors.Is(err, selector.ErrNotTerminal) {
		return confirmationRequired(command, confirmationNeeded)
	}
	return err
}

func confirmationRequired(command *cobra.Command, message string) error {
	if jsonOutputRequested(command) {
		result := cliJSONEnvelope{SchemaVersion: cliJSONSchemaVersion, OK: false,
			Error: &cliJSONError{Code: "confirmation_required", Category: "user_action", Message: message, Retryable: true, StateChanged: false, Recovery: "add --yes"},
		}
		if err := json.NewEncoder(command.OutOrStdout()).Encode(result); err != nil {
			return err
		}
		return exitCodeError{code: 2}
	}
	fmt.Fprintln(command.ErrOrStderr(), message)
	return exitCodeError{code: 2}
}

func confirmContextMutation(c *command.Context, scope, impact string) error {
	return confirmContextMutationWithArgs(c, scope, impact, nil)
}

func confirmContextMutationWithArgs(c *command.Context, scope, impact string, explicitArgs []string) error {
	command, ok := c.Context.Value(confirmationCommandKey{}).(*cobra.Command)
	if !ok {
		return errors.New("confirmation requires a CLI command context")
	}
	return confirmMutationWithArgs(command, scope, impact, explicitArgs)
}

func sortedSessionScope(ids []string) string {
	ids = append([]string(nil), ids...)
	sort.Strings(ids)
	return strings.Join(ids, ",")
}
