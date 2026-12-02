package main

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	"github.com/spf13/cobra"
)

// envHookSystemEnv is where the machine-wide ENV lives; tests swap it for a temp root.
var envHookSystemEnv = func() systemenv.Env { return systemenv.Host(runtime.GOOS) }

// envHookSystemManager is the OS service manager; tests swap it.
var envHookSystemManager = func(env systemenv.Env) systemenv.Manager { return systemenv.HostManager(env) }

// recipeWantsMachineEnv reports whether a recipe puts its vault ENV machine-wide: it has an "env"
// section and does not set "shell": false.
func recipeWantsMachineEnv(spec json.RawMessage) bool {
	var r struct {
		Env *struct {
			Shell *bool `json:"shell"`
		} `json:"env"`
	}
	if json.Unmarshal(spec, &r) != nil || r.Env == nil {
		return false
	}
	return r.Env.Shell == nil || *r.Env.Shell
}

// runSystemEnvironmentHook handles `pb env hook --install|--uninstall --system`. The daemon of a recipe
// machine runs --install at start, on every recipe change and every few minutes: it reads the recipe's
// values (with the recipe key) and rewrites every file and the service manager, unsetting removed
// names. A machine not paired from a recipe, or a recipe that declines, gets everything removed.
func runSystemEnvironmentHook(command *cobra.Command, install bool) error {
	env := envHookSystemEnv()
	manager := envHookSystemManager(env)
	out := command.OutOrStdout()
	if install {
		values, spec, isRecipe, err := recipeMachineEnvironment(command.Context(), command)
		if err != nil {
			return err // keep what is installed: a server outage never wipes the values
		}
		if !isRecipe {
			install = false // not a recipe machine: nothing is written here
		} else if recipeWantsMachineEnv(spec) {
			written, err := env.Install(values, manager)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(out, "Machine-wide recipe ENV (%d values) in %s.\n", len(values), strings.Join(written, ", "))
			return err
		}
	}
	remove := env.Remove
	if install { // a recipe machine whose recipe declines: nothing machine-wide, and pb env run need not wait
		remove = env.Decline
	}
	removed, err := remove(manager)
	if err != nil {
		return err
	}
	if len(removed) == 0 {
		_, err = fmt.Fprintln(out, "Machine-wide recipe ENV is not installed; nothing changed.")
		return err
	}
	_, err = fmt.Fprintf(out, "Machine-wide recipe ENV removed from %s.\n", strings.Join(removed, ", "))
	return err
}

// systemEnvironmentHookStatus is the machine-wide line of `pb env hook --status`.
func systemEnvironmentHookStatus(env systemenv.Env) string {
	record, err := env.ReadRecord()
	if err != nil {
		return "Machine-wide recipe ENV: not installed."
	}
	return fmt.Sprintf("Machine-wide recipe ENV: %d values in %s, the service manager and pb exec/ssh. Running services see changes after they restart.", len(record.Values), strings.Join(record.Files, ", "))
}

// doctorSystemEnvHookCheck reports the machine-wide ENV of a recipe machine.
func doctorSystemEnvHookCheck(_ context.Context, env systemenv.Env) doctorpkg.Check {
	check := doctorpkg.Check{Category: "env", Code: "env_system_hook", Status: doctorpkg.StatusPass, Summary: systemEnvironmentHookStatus(env)}
	if record, err := env.ReadRecord(); err == nil && len(record.Values) == 0 && len(record.Files) == 0 {
		check.Summary = "Machine-wide recipe ENV: off (the recipe declines it or has no vault values)."
		return check
	}
	if left := env.Leftovers(); len(left) <= 1 { // the record alone
		check.Status = doctorpkg.StatusWarning
		check.Summary = "Machine-wide recipe ENV is recorded but no file carries it."
		check.Recovery = "Restart the Paperboat daemon to rewrite it."
	}
	return check
}
