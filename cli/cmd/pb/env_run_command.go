package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/envinject"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	"github.com/spf13/cobra"
)

// envRunBudget bounds loading the ENV before the command starts; unlike shell
// startup, a first delivery may legitimately take a few seconds.
const envRunBudget = 10 * time.Second

func addEnvironmentRunCommands(root *cobra.Command) {
	root.AddCommand(&cobra.Command{
		Use:   "run -- <command> [args...]",
		Short: "Run a command with your workspace ENV in its environment",
		Long: "Run a command with the ENV of the active workspace merged into its environment, for scripts and CI " +
			"where no shell hook is installed. Values go straight to the child process: never to disk, logs or its " +
			"arguments. Stdin, stdout, stderr, signals and the exit code pass through. If the ENV cannot be loaded, " +
			"the command does not run.",
		Example: "  pb env run -- npm test\n  pb env run --workspace my-team -- ./deploy.sh --prod",
		Args:    commandArgs(cobra.MinimumNArgs(1)),
		RunE:    runEnvironmentCommand,
	})
	// load is the pb shell function of `pb env hook --install`, not a command of this binary: the binary cannot change
	// the shell that runs it. Hidden, so help lists no command that only fails; without the hook it says what to do.
	root.AddCommand(&cobra.Command{
		Hidden: true,
		Use:    "load",
		Short:  "Load your workspace ENV into the current shell",
		Long: "Load the ENV recorded by `pb env hook --install` into the current shell, like sourcing a file. " +
			"This works only through the pb shell function the hook defines in new shells; without the hook " +
			"this command only says how to set it up. Scripts and CI can use `pb env run -- <command>` instead.",
		Example: "  pb env hook --install   # once; then open a new shell\n  pb env load",
		Args:    commandArgs(cobra.NoArgs),
		RunE: func(*cobra.Command, []string) error {
			return localArgumentError("`pb env load` needs the shell hook: run `pb env hook --install` and open a new shell, " +
				"or run a single command with `pb env run -- <command>`")
		},
	})
}

func runEnvironmentCommand(command *cobra.Command, args []string) error {
	if command.ArgsLenAtDash() != 0 {
		return localArgumentError("put -- before the command: pb env run -- <command> [args...]")
	}
	values, err := loadEnvironmentForRun(command)
	if err != nil {
		return err
	}
	return runWithEnvironment(command, args, values)
}

func runWithEnvironment(command *cobra.Command, args, values []string) error {
	// user-console: the child of the user's own `pb env run`.
	child := exec.Command(args[0], args[1:]...)
	child.Env = append(os.Environ(), values...) // the last duplicate wins
	child.Stdin, child.Stdout, child.Stderr = command.InOrStdin(), command.OutOrStdout(), command.ErrOrStderr()
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	if err := child.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return localArgumentError(fmt.Sprintf("cannot run %s: not found on PATH", args[0]))
		}
		return fmt.Errorf("cannot run %s: %w", args[0], err)
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case sig := <-signals:
				_ = child.Process.Signal(sig)
			case <-done:
				return
			}
		}
	}()
	err := child.Wait()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code := exit.ExitCode()
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			code = 128 + int(status.Signal())
		}
		return exitCodeError{code: code}
	}
	return err
}

// envRunRecipeWait bounds how long `pb env run` on a recipe machine waits for a daemon started moments
// before (`pb daemon --foreground &` then `pb env run -- npm start`) to load the recipe's values.
const envRunRecipeWait = 30 * time.Second

// loadEnvironmentForRun is the account's ENV plus, on a recipe machine, the recipe's values.
func loadEnvironmentForRun(command *cobra.Command) ([]string, error) {
	values, err := loadAccountEnvironmentForRun(command)
	if !recipeMachineHere(command) {
		return values, err
	}
	var fetched recipeFetchError
	if err != nil && !sessionauth.RecipeAccessEnded(err) && !errors.As(err, &fetched) {
		// Whatever the account path answered (pending, offline, no login, or the local runtime's final refusal),
		// the recipe's own check still runs: only Paperboat's direct answer about the recipe removes the local
		// copy. A refusal for one workspace, or a forged local answer, never does. When this load's own recipe
		// fetch already failed (not finally), asking again would only wait for the same failure.
		if vaultErr := recheckRecipeAccess(command); sessionauth.RecipeAccessEnded(vaultErr) {
			err = errors.Join(err, vaultErr)
		}
	}
	if envAccessEnded(err) {
		return nil, accessEndedForRun(envHookSystemEnv(), err)
	}
	machine := waitMachineRecipeValues(command.Context(), envHookSystemEnv(), envRunRecipeWait, 500*time.Millisecond, command.ErrOrStderr())
	if err != nil {
		// A container's root has no login of its own, or the runtime or server is out of reach: the copy
		// the daemon keeps is the recipe's ENV until the server's final answer removes it (offline until revoked).
		if len(machine) > 0 {
			return machine, nil
		}
		return nil, err
	}
	return systemenv.AddMissing(values, machine), nil
}

// recipeRecheckBudget bounds the recipe re-check: an answer about the recipe takes well under a second, and an
// offline run must not wait the account load's budget twice.
const recipeRecheckBudget = 3 * time.Second

// recheckRecipeAccess asks the server for the recipe's vaults, for its answer only.
func recheckRecipeAccess(command *cobra.Command) error {
	ctx, cancel := context.WithTimeout(command.Context(), recipeRecheckBudget)
	defer cancel()
	_, err := recipeVaultEnvironment(ctx, command)
	return err
}

// envAccessEnded: Paperboat said, finally, that this machine may no longer read its ENV: the recipe's (the
// recipe session or the recipe itself, P-21) or the account's, as the runtime reports it.
func envAccessEnded(err error) bool {
	var ended *envinject.AccessEndedError
	return errors.As(err, &ended) && ended != nil || sessionauth.RecipeAccessEnded(err)
}

// accessEndedForRun: the command does not run on the local copy after Paperboat's final answer. When that answer
// is the server's own about the recipe, the copy goes where the daemon would remove it (its own scope, not root's
// machine-wide copy read by a plain user), as the daemon's `pb env hook --install --system` does on the same answer.
func accessEndedForRun(env systemenv.Env, err error) error {
	kind := "the recipe was revoked or this machine was removed"
	recipeEnded := sessionauth.RecipeAccessEnded(err)
	var ended *envinject.AccessEndedError
	if !recipeEnded && errors.As(err, &ended) && ended != nil {
		kind = ended.Kind
	}
	message := "Paperboat ENV not loaded: access ended (" + kind + ")"
	if recipeEnded && env.UserHome == "" {
		if removeErr := declineRecipeEnv(env); removeErr != nil {
			return envCommandError(errors.Join(err, removeErr), message+"; "+removeErr.Error()+"; the command did not run.")
		}
		message += "; the recipe ENV was removed from this machine"
	}
	return envCommandError(err, message+"; the command did not run.")
}

// recipeMachineHere: this machine was (or is being) paired from a recipe.
func recipeMachineHere(command *cobra.Command) bool {
	if strings.TrimSpace(os.Getenv("PB_RECIPE")) != "" {
		return true
	}
	if _, err := envHookSystemEnv().ReadRecord(); err == nil {
		return true
	}
	path := configPathFlag(command)
	if path == "" {
		path, _ = config.DefaultPath()
	}
	_, err := os.Lstat(recipekey.Path(path))
	return err == nil
}

// waitMachineRecipeValues returns the machine-wide recipe values, waiting up to budget for the daemon
// to write them, with one progress line and the elapsed time.
func waitMachineRecipeValues(ctx context.Context, env systemenv.Env, budget, interval time.Duration, progress io.Writer) []string {
	if _, err := env.ReadRecord(); err == nil {
		return env.Values()
	}
	end := hostruntimecmd.StartWaitStep(progress, "Waiting for the Paperboat daemon to load the recipe ENV...")
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	timeout := time.NewTimer(budget)
	defer timeout.Stop()
	for {
		select {
		case <-ctx.Done():
			end(false)
			return nil
		case <-timeout.C:
			end(false)
			fmt.Fprintln(progress, "The recipe ENV is not ready; running without it")
			return nil
		case <-ticker.C:
			if _, err := env.ReadRecord(); err == nil {
				end(true)
				return env.Values()
			}
		}
	}
}

// loadAccountEnvironmentForRun resolves the logged-in account and active workspace
// and asks the runtime, which asks Paperboat every time (the shell hook may get a copy up to a minute old).
func loadAccountEnvironmentForRun(command *cobra.Command) ([]string, error) {
	fail := func(reason string) error {
		return &envCommandFailure{message: "Paperboat ENV not loaded: " + reason + "; the command did not run."}
	}
	record, err := currentEnvHookRecord(command, fail)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(command.Context(), envRunBudget)
	defer cancel()
	result := withRecipeVaults(ctx, command, loadFromRuntime(ctx, command, record, runtime.ShellEnvironmentLaunchPath))
	if result.held && result.reason == "" {
		fmt.Fprintln(command.ErrOrStderr(), environmentHeldMessage)
	}
	return accountValuesForRun(result)
}

// accountValuesForRun is what pb env run uses of one hook load; a failure keeps its typed cause.
func accountValuesForRun(result envHookResult) ([]string, error) {
	switch {
	case result.quiet:
		return nil, envCommandError(nil, "Paperboat ENV not loaded: this machine belongs to another Paperboat account; the command did not run.")
	case result.reason != "":
		return nil, envCommandError(result.err, "Paperboat ENV not loaded: "+result.reason+"; the command did not run.")
	}
	values := make([]string, 0, len(result.values))
	for _, entry := range result.values {
		if name, _, ok := strings.Cut(entry, "="); ok && envHookName(name) {
			values = append(values, entry)
		}
	}
	return values, nil
}

// currentEnvHookRecord is the logged-in account and active workspace in the form the runtime is asked with.
func currentEnvHookRecord(command *cobra.Command, fail func(reason string) error) (envHookRecord, error) {
	cfg, err := workspaceConfig(configPathFlag(command), "")
	if err != nil {
		return envHookRecord{}, err
	}
	account, err := workspaceAccountID(cfg)
	if errors.Is(err, config.ErrNoCredentials) || err == nil && account == "" {
		return envHookRecord{}, fail("log in first with `pb login`")
	}
	if err != nil {
		return envHookRecord{}, fmt.Errorf("read the logged-in account: %w", err)
	}
	workspace, err := effectiveWorkspace(command)
	if err != nil {
		return envHookRecord{}, err
	}
	return envHookRecord{Schema: envHookSchema, ServerURL: cfg.ServerURL, AccountID: account, WorkspaceID: workspace}, nil
}
