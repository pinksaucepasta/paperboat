package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/dotenv"
	"github.com/spf13/cobra"
)

func addEnvironmentImportCommand(root *cobra.Command) {
	load := &cobra.Command{
		Use:   "import <file>",
		Short: "Set every variable in a .env file",
		Long: "Set every variable in a .env file for all your machines, one machine (--machine), your team (--team) or a " +
			"vault (--vault), in one step: all of them or none. Names already set there get the file's value; others stay. " +
			"Use - to read stdin. The file is not changed.",
		Example: "  pb env import .env\n  pb env import .env.production --team\n  pb env import - --machine web-1 < .env",
		Args:    commandArgs(cobra.ExactArgs(1)),
		RunE:    func(command *cobra.Command, args []string) error { return importEnvironmentVariables(command, args[0]) },
	}
	addPlaceFlags(load, "a vault that recipes read (pb env vault list)")
	load.Flags().Bool("json", false, "print the imported and skipped names as JSON, never values")
	root.AddCommand(load)
}

func importEnvironmentVariables(command *cobra.Command, path string) error {
	team, machine, vault, err := placeFlags(command)
	if err != nil {
		return err
	}
	input := command.InOrStdin()
	if path != "-" {
		file, err := os.Open(path)
		if err != nil {
			return userInputFileError("could not read the .env file; check its path and permissions", err)
		}
		defer file.Close()
		input = file
	}
	text, err := io.ReadAll(io.LimitReader(input, dotenv.MaxBytes+1))
	defer clear(text)
	if err != nil {
		return safeCommandFailureFor("could not read the .env file", err)
	}
	variables, skipped, err := dotenv.Parse(string(text))
	if err != nil {
		return localArgumentError(err.Error())
	}
	if len(variables) == 0 {
		return localArgumentError("no variables found; a .env file has one NAME=value per line")
	}
	names, values := make([]string, 0, len(variables)), make(map[string][]byte, len(variables))
	for _, variable := range variables {
		if err := environmentVariableValueError([]byte(variable.Value)); err != nil {
			return localArgumentError(variable.Name + ": " + err.Error())
		}
		names = append(names, variable.Name)
		values[variable.Name] = []byte(variable.Value)
	}
	label := "in vault " + vault
	if vault != "" {
		err = changeNamedVaultValues(command, vault, values, false)
	} else {
		var target vaultScopeTarget
		target, err = setEnvironmentVariables(command, team, machine, func() (map[string][]byte, error) { return values, nil })
		label = "for " + target.label
	}
	if err != nil {
		return err
	}
	if jsonOutputRequested(command) {
		return writeCLIJSON(command.OutOrStdout(), map[string]any{"names": names, "skipped": skipped, "team": team, "machine": machine, "vault": vault})
	}
	fmt.Fprintf(command.OutOrStdout(), "Set %d variable%s %s: %s\n", len(names), plural(len(names)), label, strings.Join(names, ", "))
	for _, line := range skipped {
		fmt.Fprintf(command.ErrOrStderr(), "Skipped line %d: %s\n", line.Line, strings.TrimSpace(line.Name+" "+line.Reason))
	}
	return nil
}
