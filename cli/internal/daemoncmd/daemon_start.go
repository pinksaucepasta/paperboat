package daemoncmd

import (
	"context"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	"github.com/spf13/cobra"
	"io"
	"os"
	goruntime "runtime"
	"strings"
	"time"
)

// daemonStartWait bounds `pb daemon start`: pairing from PB_RECIPE and the first recipe read included.
const daemonStartWait = 2 * time.Minute

// daemonStarter is `pb daemon start`: start `pb daemon --foreground` detached and return once it runs
// and, on a recipe machine, has written the recipe's values machine-wide.
type daemonStarter struct {
	running func() bool  // a pb daemon --foreground already runs
	spawn   func() error // start one detached
	ready   func() bool  // the recipe values are machine-wide (true at once without a recipe)
	logPath string
}

func (s daemonStarter) start(ctx context.Context, out io.Writer, budget, interval time.Duration) error {
	if s.running() && s.ready() {
		return nil
	}
	if !s.running() {
		if err := s.spawn(); err != nil {
			return fmt.Errorf("start the Paperboat daemon: %w", err)
		}
	}
	started := time.Now()
	frames := []string{"|", "/", "-", `\`}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	deadline := time.NewTimer(budget)
	defer deadline.Stop()
	for i := 0; ; i++ {
		step := "loading the recipe ENV"
		if !s.running() {
			step = "starting"
		}
		fmt.Fprintf(out, "\r%s Paperboat daemon: %s (%ds)", frames[i%len(frames)], step, int(time.Since(started).Seconds()))
		if s.running() && s.ready() {
			fmt.Fprintf(out, "\r%s\r", strings.Repeat(" ", 60)) // the command prints the result
			return nil
		}
		select {
		case <-ctx.Done():
			fmt.Fprintln(out)
			return ctx.Err()
		case <-deadline.C:
			fmt.Fprintln(out)
			if !s.running() {
				return fmt.Errorf("the Paperboat daemon exited while starting; its output is in %s", s.logPath)
			}
			return errors.New("the Paperboat daemon runs but did not load the recipe ENV within " + budget.String() + "; its output is in " + s.logPath)
		case <-ticker.C:
		}
	}
}

// managedByService is hasServiceManager; a variable for tests.
var managedByService = hasServiceManager

func daemonStartCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "start",
		Short: "Bring this machine online: start Paperboat in the background (undoes pb daemon stop)",
		Args:  commandArgs(cobra.NoArgs),
		RunE:  func(command *cobra.Command, _ []string) error { return runDaemonStart(command) },
	}
	command.Flags().Bool("json", false, "print JSON")
	return command
}

// runDaemonStart brings this machine online: it starts paperboatd when it does not run (the installed unit, or
// pb daemon --foreground detached in a container without an init), undoes the owner's stop, and returns once the
// host is ready and, on a recipe machine, the recipe's ENV is machine-wide.
func runDaemonStart(command *cobra.Command) error {
	progress := command.ErrOrStderr()
	if jsonOutput, _ := command.Flags().GetBool("json"); jsonOutput {
		progress = io.Discard
	}
	ctx, cancel := context.WithTimeout(command.Context(), serviceTimeout)
	defer cancel()
	before, statusErr := AdminStatus(ctx)
	if errors.Is(statusErr, adminapi.ErrUnavailable) && !managedByService() {
		if err := runDetachedDaemonStart(command, progress); err != nil {
			return err
		}
		if _, err := adminDo(ctx, adminapi.Request{Op: adminapi.OpOnline}); err != nil { // a stop from before the container restarted
			return err
		}
	} else {
		// An administrator's systemctl/launchctl/SCM stop is undone too (P-14).
		if _, err := AdminDoStarting(ctx, adminapi.Request{Op: adminapi.OpOnline}); err != nil {
			return err
		}
		if err := reportHostReady(ctx, command, "start"); err != nil {
			return err
		}
		configPath, _ := command.Flags().GetString("config")
		keyPath := configPath
		if keyPath == "" {
			keyPath, _ = config.DefaultPath()
		}
		env := systemenv.Host(goruntime.GOOS)
		if err := (daemonStarter{
			running: func() bool { return true },
			ready:   func() bool { return recipeEnvReady(keyPath, env) },
			logPath: "pb doctor",
		}).start(command.Context(), progress, daemonStartWait, 500*time.Millisecond); err != nil {
			return err
		}
	}
	message := "The Paperboat daemon is running: this machine is online."
	if statusErr == nil && before.Online && before.HostReady {
		message = "The Paperboat daemon is already running."
	}
	return writeDaemonCommandResult(command, map[string]any{"service": daemonServiceName, "action": "start", "completed": true}, message)
}

// recipeEnvReady: without a recipe (no key, no PB_RECIPE) there is nothing to wait for; with one, the
// machine record exists (values, or the recipe's recorded opt-out).
func recipeEnvReady(keyPath string, env systemenv.Env) bool {
	_, keyErr := os.Lstat(recipekey.Path(keyPath))
	if keyErr != nil && strings.TrimSpace(os.Getenv("PB_RECIPE")) == "" {
		return true
	}
	_, err := env.ReadRecord()
	return err == nil
}
