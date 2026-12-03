//go:build !windows

package daemoncmd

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

	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
)

// recipeEnvWait bounds how long `pb daemon --foreground -- <command>` waits for a first recipe pairing
// (PB_RECIPE) to deliver the values before it starts the command anyway.
const recipeEnvWait = 90 * time.Second

// foregroundChild is `pb daemon --foreground -- <command…>`: the Paperboat service runs, the recipe's
// values are loaded machine-wide, then the command runs as a child with them in its environment
// (values set on the container win), gets every stop signal and gives the exit code.
type foregroundChild struct {
	argv    []string
	service func(context.Context) int      // the foreground Paperboat service
	values  func(context.Context) []string // the recipe values, once ready
	refresh func(context.Context)          // keeps them current while the command runs
	stderr  io.Writer
	signals []os.Signal
}

func (f foregroundChild) run(ctx context.Context) int {
	serviceCtx, stopService := context.WithCancel(ctx)
	defer stopService()
	serviceDone := make(chan int, 1)
	go func() { serviceDone <- f.service(serviceCtx) }()
	stop := func() {
		stopService()
		select {
		case <-serviceDone:
		case <-time.After(30 * time.Second):
			fmt.Fprintln(f.stderr, "paperboat container: the Paperboat service did not stop within 30s")
		}
	}

	forward := make(chan os.Signal, 8)
	signal.Notify(forward, f.signals...)
	defer signal.Stop(forward)
	command := exec.Command(f.argv[0], f.argv[1:]...)
	command.Env = systemenv.AddMissing(os.Environ(), f.values(ctx))
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := command.Start(); err != nil {
		fmt.Fprintln(f.stderr, "paperboat container: starting "+f.argv[0]+": "+err.Error())
		stop()
		return 127
	}
	if f.refresh != nil {
		go f.refresh(serviceCtx)
	}
	exited := make(chan error, 1)
	go func() { exited <- command.Wait() }()
	var waitErr error
wait:
	for {
		select {
		case sig := <-forward:
			_ = command.Process.Signal(sig)
		case waitErr = <-exited:
			break wait
		}
	}
	stop()
	return childExitCode(waitErr)
}

func childExitCode(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 128 + int(status.Signal())
		}
		return exit.ExitCode()
	}
	return 1
}

var foregroundSignals = []os.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGUSR1, syscall.SIGUSR2, syscall.SIGWINCH}

// waitRecipeValues installs the machine-wide recipe ENV once the machine is paired from a recipe and
// returns it. Without a recipe (no key, no PB_RECIPE) it returns at once.
func waitRecipeValues(configPath string, env systemenv.Env, run recipeRunner, stderr io.Writer) func(context.Context) []string {
	return func(ctx context.Context) []string {
		deadline := time.Now().Add(recipeEnvWait)
		var installErr error
		for {
			if _, isRecipe, _ := recipekey.Load(configPath); isRecipe {
				if _, installErr = run(ctx, "env", "hook", "--install", "--system"); installErr == nil {
					return env.Values()
				}
			} else if strings.TrimSpace(os.Getenv("PB_RECIPE")) == "" {
				return env.Values()
			}
			if time.Now().After(deadline) || ctx.Err() != nil {
				if installErr != nil {
					_, _ = fmt.Fprintf(stderr, "pb: install the recipe ENV: %v\nThe command starts without it; run `pb doctor` for details.\n", installErr)
				}
				return env.Values() // the last values, if an earlier start installed them
			}
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
		}
	}
}
