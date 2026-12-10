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
		_, err := fmt.Fprintln(out, "The Paperboat daemon is already running.")
		return err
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
			_, err := fmt.Fprintf(out, "\rPaperboat daemon is running (%ds).%s\n", int(time.Since(started).Seconds()), "          ")
			return err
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

// daemonStartCommand is registered on every OS so the CLI reference is the same everywhere; it runs
// only on Linux (containers without an init).
func daemonStartCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "start",
		Short: "Start Paperboat in the background and return once it runs with the recipe ENV",
		Long:  "Starts Paperboat and returns once it runs and, on a machine paired from a recipe, has loaded the recipe's ENV. Where Paperboat is installed as a service (systemd, launchd, the Windows service) it starts that service; in a container without an init it starts pb daemon --foreground detached. In a container: pb daemon start && pb env run -- npm start. Does nothing when Paperboat already runs.",
		Args:  commandArgs(cobra.NoArgs),
		RunE:  func(command *cobra.Command, _ []string) error { return runDaemonStart(command) },
	}
}

func runDaemonStart(command *cobra.Command) error {
	if !hasServiceManager() {
		return runDetachedDaemonStart(command)
	}
	// With a service manager going online starts the host child, and first a stopped unit (pb service start).
	onlineCtx, cancel := context.WithTimeout(command.Context(), serviceTimeout)
	_, err := AdminDoStarting(onlineCtx, adminapi.Request{Op: adminapi.OpOnline})
	cancel()
	if err != nil {
		return err
	}
	configPath, _ := command.Flags().GetString("config")
	keyPath := configPath
	if keyPath == "" {
		keyPath, _ = config.DefaultPath()
	}
	env := systemenv.Host(goruntime.GOOS)
	return daemonStarter{
		running: func() bool { return true },
		spawn:   func() error { return nil },
		ready:   func() bool { return recipeEnvReady(keyPath, env) },
		logPath: "pb doctor",
	}.start(command.Context(), command.ErrOrStderr(), daemonStartWait, 500*time.Millisecond)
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
