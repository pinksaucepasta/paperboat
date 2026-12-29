package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/shared/prompt"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/spf13/cobra"
)

type confirmationCommandKey struct{}

// addYesFlag registers --yes on a destructive command: the answer a script gives instead of the question.
func addYesFlag(command *cobra.Command) {
	command.Flags().Bool("yes", false, "do not ask for confirmation")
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
	if askedInHome(command) {
		confirmed, err := prompt.Confirm(prompt.ConfirmOptions{Context: command.Context(), Title: "Confirm change", Description: impact, Output: command.ErrOrStderr()})
		if err != nil {
			return err
		}
		if !confirmed {
			return prompt.ErrCanceled
		}
		return nil
	}
	if !canAsk(command) {
		return confirmationRequired(command, message)
	}
	return askYesNo(command, impact)
}

// confirmPermanent asks for the name of what is about to be deleted for good. --yes skips the question; without a terminal
// and without --yes nothing happens. name is only looked up when the question is asked.
func confirmPermanent(command *cobra.Command, impact string, name func() (string, error)) error {
	if yes, _ := command.Flags().GetBool("yes"); yes {
		return nil
	}
	if !askedInHome(command) && !canAsk(command) {
		return confirmationRequired(command, confirmationNeeded)
	}
	return askName(command, impact, name)
}

func askedInHome(command *cobra.Command) bool {
	ctx := command.Context()
	return ctx != nil && ctx.Value(homeInteractiveConfirmation{}) == true
}

// canAsk reports whether a question can be put to a person: a terminal, and no machine-readable output.
func canAsk(command *cobra.Command) bool {
	return !jsonOutputRequested(command) && confirmInputIsTerminal(command)
}

// confirmInputIsTerminal is replaced by tests.
var confirmInputIsTerminal = updateInputIsTerminal

func askYesNo(command *cobra.Command, impact string) error {
	fmt.Fprintf(command.ErrOrStderr(), "%s [y/N] ", impact)
	switch strings.ToLower(readAnswer(command)) {
	case "y", "yes":
		return nil
	}
	return prompt.ErrCanceled
}

func askName(command *cobra.Command, impact string, name func() (string, error)) error {
	want, err := name()
	if err != nil {
		return err
	}
	answer := ""
	if askedInHome(command) {
		answer, err = homeDependenciesOf(command.Context()).promptText(prompt.TextOptions{Context: command.Context(), Title: "Type " + want + " to confirm", Description: impact + " This cannot be undone.", Output: command.ErrOrStderr()})
		if err != nil {
			return err
		}
	} else {
		fmt.Fprintf(command.ErrOrStderr(), "%s This cannot be undone.\nType %s to confirm: ", impact, want)
		answer = readAnswer(command)
	}
	if strings.TrimSpace(answer) != want {
		return prompt.ErrCanceled
	}
	return nil
}

// readAnswer reads one line without reading past it, so a later question still gets its own line.
func readAnswer(command *cobra.Command) string {
	var line []byte
	var one [1]byte
	for len(line) < 256 {
		if n, err := command.InOrStdin().Read(one[:]); n == 0 || err != nil || one[0] == '\n' {
			break
		}
		line = append(line, one[0])
	}
	return strings.TrimSpace(string(line))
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
	return confirmContextMutationMessage(c, scope, impact, confirmationNeeded)
}

// confirmContextMutationMessage is confirmContextMutation with its own message for a run that cannot be asked:
// the impact is what the person confirms on a terminal, and the message is what a script without --yes is told.
func confirmContextMutationMessage(c *command.Context, _, impact, message string) error {
	command, ok := c.Context.Value(confirmationCommandKey{}).(*cobra.Command)
	if !ok {
		return errors.New("confirmation requires a CLI command context")
	}
	return confirmOr(command, impact, message)
}

func sortedSessionScope(ids []string) string {
	ids = append([]string(nil), ids...)
	sort.Strings(ids)
	return strings.Join(ids, ",")
}
