package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/user"
	"runtime"
	"strings"

	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	"github.com/spf13/cobra"
)

// envHookSystemEnv is where the machine-wide ENV lives; tests swap it for a temp root.
var envHookSystemEnv = func() systemenv.Env { return systemenv.Host(runtime.GOOS) }

// readRecipeMachineEnvironment reads the recipe's values from the server; tests swap it.
var readRecipeMachineEnvironment = recipeMachineEnvironment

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

// runSystemEnvironmentHook handles `pb env hook --install|--uninstall --system`. The host child of a recipe
// machine (the login user) runs --install at start, on every recipe change and every few minutes: it
// reads the recipe's values (with the user's recipe key) and rewrites the user's own startup files. A
// machine not paired from a recipe, or a recipe that declines, gets everything removed. The machine-wide
// scope is paperboatd's (recipeenv); --install as root changes nothing.
func runSystemEnvironmentHook(command *cobra.Command, install bool) error {
	env := envHookSystemEnv()
	manager := envHookSystemManager(env)
	out := command.OutOrStdout()
	if env.UserHome != "" { // root owns the machine-wide copy: read it, drop this user's own
		own := env
		own.Home, own.UserHome = env.UserHome, ""
		if _, err := own.Remove(envHookSystemManager(own)); err != nil {
			return fmt.Errorf("remove this user's own recipe ENV (root installed it machine-wide): %w", err)
		}
		_, err := fmt.Fprintln(out, "Machine-wide recipe ENV is managed by an administrator; this user's own copy is removed.")
		return err
	}
	if install && env.MachineWide() {
		// Only paperboatd writes the machine scope, from root's recipe binding (hostruntime/recipeenv). A
		// root pb (the host child when the login user is root, or sudo) never reads the user's recipe key
		// into /etc, the service manager or HKLM.
		_, err := fmt.Fprintln(out, "Machine-wide recipe ENV is applied by the Paperboat service from the recipe binding (an administrator runs pb pair pbr_…); nothing changed.")
		return err
	}
	if install {
		values, spec, isRecipe, err := readRecipeMachineEnvironment(command.Context(), command)
		if err != nil && sessionauth.RecipeAccessEnded(err) {
			// The server said, finally, that this machine may no longer read the recipe (revoked, machine
			// removed): its values go too (P-21). `pb daemon --foreground` containers have only this refresh.
			if removeErr := declineRecipeEnv(env); removeErr != nil {
				return errors.Join(err, removeErr)
			}
			return fmt.Errorf("%w; the recipe ENV was removed from this machine", err)
		}
		if err != nil {
			return err // keep what is installed: a server outage never wipes the values
		}
		if !isRecipe {
			install = false // not a recipe machine: nothing is written here
		} else if recipeWantsMachineEnv(spec) {
			written, err := env.Install(values, manager)
			if err != nil {
				return fmt.Errorf("install the recipe ENV: %w; %s", err, installFix(env))
			}
			_, err = fmt.Fprintf(out, "%s (%d values) in %s. It reaches %s.%s\n", recipeEnvScopeName(env), len(values), strings.Join(written, ", "), env.Reach(), machineWideHint(env))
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

// declineRecipeEnv removes the recipe ENV of env's scope after the server's final answer (P-21) and
// records the decline, so `pb env run` does not wait for values that will never come.
func declineRecipeEnv(env systemenv.Env) error {
	if _, err := env.Decline(envHookSystemManager(env)); err != nil {
		return fmt.Errorf("remove the recipe ENV this machine may no longer read: %w", err)
	}
	return nil
}

// recipeEnvScopeName names the scope of the recipe ENV in pb's messages: machine-wide (root or an
// administrator installed it) or this user's only (the daemon runs as the signed-in user, P-06).
func recipeEnvScopeName(env systemenv.Env) string {
	if env.MachineWide() {
		return "Machine-wide recipe ENV"
	}
	return "Recipe ENV for this user only"
}

// machineWideHint says how to reach what a user-scope install does not.
func machineWideHint(env systemenv.Env) string {
	if env.MachineWide() {
		return ""
	}
	return " Services and other users get it only from a machine-wide install (the recipe install run as root or an administrator)."
}

// systemEnvironmentHookStatus is the recipe ENV line of `pb env hook --status`: its scope and what it reaches.
func systemEnvironmentHookStatus(env systemenv.Env) string {
	record, err := env.ReadRecord()
	if err != nil {
		return recipeEnvScopeName(env) + ": not installed."
	}
	if len(record.Values) == 0 && len(record.Files) == 0 {
		return recipeEnvScopeName(env) + ": off (the recipe declines it, has no vault values, or this machine may no longer read it)."
	}
	restart := ""
	if env.MachineWide() {
		restart = " Running services see changes after they restart."
	}
	return fmt.Sprintf("%s: %d values in %s; it reaches %s.%s%s", recipeEnvScopeName(env), len(record.Values), strings.Join(record.Files, ", "), env.Reach(), restart, machineWideHint(env))
}

// installFix says what to do when the install fails: the machine-wide copy needs root or an
// administrator; a user's copy needs its own files writable.
func installFix(env systemenv.Env) string {
	if env.Home == "" {
		return "the machine-wide ENV needs administrator rights: run `sudo pb env hook --install --system` (Windows: from an elevated prompt)"
	}
	return "make those files writable by this user, then run `pb env hook --install --system`"
}

// lookupUser finds the sudo user's account; tests swap it.
var lookupUser = user.Lookup

// removeRecipeEnv takes the recipe ENV out of this process's scope and, when that is the machine
// scope, out of home too: an install made by this user before root installed machine-wide.
func removeRecipeEnv(home string) error {
	env := envHookSystemEnv()
	var err error
	if env.Home == "" {
		// The root binding goes first: whatever fails later, a paperboatd still running finds no binding and
		// removes what it applied, and the next boot applies nothing (P8 #6).
		err = removeIfExists(statedir.RecipeBindingFile())
	}
	_, removeErr := env.Uninstall(envHookSystemManager(env))
	err = errors.Join(err, removeErr)
	if env.Home == "" && removeErr == nil {
		err = errors.Join(err, removeIfExists(statedir.SystemEnvAppliedFile()))
	}
	if name := os.Getenv("SUDO_USER"); env.Home == "" && name != "" { // `sudo pb uninstall`: HOME is root's
		if account, lookupErr := lookupUser(name); lookupErr == nil {
			home = account.HomeDir
		}
	}
	if env.Home == "" && home != "" {
		own := env
		own.Home = home
		_, userErr := own.Uninstall(envHookSystemManager(own))
		err = errors.Join(err, userErr)
	}
	return err
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// isRecipeMachine reports whether this machine was paired from a recipe.
func isRecipeMachine(command *cobra.Command) bool {
	cfg, err := config.Load(configPathFlag(command))
	if err != nil {
		return false
	}
	_, ok, _ := recipekey.Load(cfg.Path())
	return ok
}

// doctorSystemEnvHookCheck reports the machine-wide ENV of a recipe machine.
func doctorSystemEnvHookCheck(_ context.Context, env systemenv.Env) doctorpkg.Check {
	check := doctorpkg.Check{Category: "env", Code: "env_system_hook", Status: doctorpkg.StatusPass, Summary: systemEnvironmentHookStatus(env)}
	if _, err := env.ReadRecord(); err != nil { // a recipe machine whose install never succeeded
		check.Status = doctorpkg.StatusFail
		check.Summary = "The recipe's ENV is not installed on this machine."
		check.Recovery = "Run `pb env hook --install --system` to see why, fix it, then restart the Paperboat daemon."
		return check
	}
	if _, err := os.Lstat(env.PendingPath()); err == nil { // an unset or Set the service manager refused or did not finish
		check.Status = doctorpkg.StatusWarning
		check.Summary = "Some machine-wide recipe ENV names may still hold an old value in the service manager."
		check.Recovery = "Run `pb env hook --install --system` again to finish the change."
		return check
	}
	if record, err := env.ReadRecord(); err == nil && len(record.Values) == 0 && len(record.Files) == 0 {
		check.Summary = "Machine-wide recipe ENV: off (the recipe declines it or has no vault values)."
		return check
	}
	if left := env.Leftovers(); len(left) <= 1 { // the record alone (no pending file: returned above)
		check.Status = doctorpkg.StatusWarning
		check.Summary = "Machine-wide recipe ENV is recorded but no file carries it."
		check.Recovery = "Restart the Paperboat daemon to rewrite it."
	}
	return check
}
