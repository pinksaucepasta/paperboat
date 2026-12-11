//go:build !windows

package daemoncmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	"github.com/spf13/cobra"
)

// covR2DaemonMainCommand builds the daemon command the foreground wiring reads its --config flag and
// stderr from, with no recipe key beside the config.
func covR2DaemonMainCommand(t *testing.T, configPath string, stderr io.Writer) *cobra.Command {
	t.Helper()
	command := NewCommand()
	command.SetContext(context.Background())
	command.SetErr(stderr)
	if err := command.ParseFlags([]string{"--config", configPath}); err != nil {
		t.Fatalf("parse --config: %v", err)
	}
	return command
}

// covR2DaemonMainSystemEnv is a systemenv rooted at a temp dir, pre-loaded with values when given.
func covR2DaemonMainSystemEnv(t *testing.T, values map[string]string) systemenv.Env {
	t.Helper()
	env := systemenv.Env{GOOS: goruntime.GOOS, Root: t.TempDir(), Getenv: os.Getenv, Exists: func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}}
	if len(values) > 0 {
		if _, err := env.Install(values, nil); err != nil {
			t.Fatal(err)
		}
	}
	return env
}

// covR2DaemonMainFakeRunner records each pb invocation (mutex-guarded: the cancelled-context test calls it
// from a goroutine) and optionally installs values the way the real `env hook` would.
func covR2DaemonMainFakeRunner(runErr error, install func()) (recipeRunner, func() [][]string) {
	var mu sync.Mutex
	var calls [][]string
	runner := func(_ context.Context, args ...string) ([]byte, error) {
		mu.Lock()
		calls = append(calls, append([]string(nil), args...))
		mu.Unlock()
		if install != nil {
			install()
		}
		return nil, runErr
	}
	return runner, func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		return append([][]string(nil), calls...)
	}
}

// covR2DaemonMainRecipeConfig saves a valid recipe key beside a temp config and returns the config path.
func covR2DaemonMainRecipeConfig(t *testing.T) string {
	t.Helper()
	configPath := filepath.Join(t.TempDir(), "config.json")
	file := recipekey.File{TokenID: "abcdefghij", PrivateKey: bytes.Repeat([]byte{1}, 32), Machine: bytes.Repeat([]byte{2}, 32)}
	if err := recipekey.Save(configPath, file); err != nil {
		t.Fatal(err)
	}
	return configPath
}

// foregroundWithChild must pass its argv through to the child (its exit code is the result), run the service
// foreground with this command, and stop that service once the child has exited.
func TestCovR2DaemonMainForegroundWithChildWiresArgvAndService(t *testing.T) {
	t.Setenv("PB_RECIPE", "")
	command := covR2DaemonMainCommand(t, filepath.Join(t.TempDir(), "config.json"), &bytes.Buffer{})

	previous := paperboatdRun
	t.Cleanup(func() { paperboatdRun = previous })
	var serviceCalls atomic.Int32
	var serviceForeground atomic.Bool
	var serviceCommand atomic.Bool
	stopped := make(chan struct{})
	paperboatdRun = func(ctx context.Context, cmd *cobra.Command, foreground bool) int {
		serviceCalls.Add(1)
		serviceForeground.Store(foreground)
		serviceCommand.Store(cmd == command)
		<-ctx.Done()
		close(stopped)
		return 0
	}

	if code := foregroundWithChild(command, []string{"sh", "-c", "exit 9"}); code != 9 {
		t.Fatalf("exit code %d, want the child's 9", code)
	}
	if serviceCalls.Load() != 1 {
		t.Fatalf("service ran %d times, want once", serviceCalls.Load())
	}
	if !serviceForeground.Load() {
		t.Fatal("service was not asked to run in the foreground")
	}
	if !serviceCommand.Load() {
		t.Fatal("service was not given this command")
	}
	select {
	case <-stopped:
	default:
		t.Fatal("service was not stopped after the child exited")
	}
}

// foregroundRecipeEnv binds the host values without a recipe (immediately, not after the 90s pairing wait),
// the foreground signal set, the command's stderr, and a refresh that stops with its context instead of
// waiting out the 5-minute tick.
func TestCovR2DaemonMainForegroundRecipeEnvWiring(t *testing.T) {
	t.Setenv("PB_RECIPE", "")
	var stderr bytes.Buffer
	command := covR2DaemonMainCommand(t, filepath.Join(t.TempDir(), "config.json"), &stderr)

	f := foregroundRecipeEnv(command)
	if f.values == nil || f.refresh == nil {
		t.Fatal("values and refresh must be bound")
	}
	if len(f.signals) != len(foregroundSignals) {
		t.Fatalf("signals=%v, want the foreground signal set", f.signals)
	}
	for i := range foregroundSignals {
		if f.signals[i] != foregroundSignals[i] {
			t.Fatalf("signals[%d]=%v, want %v", i, f.signals[i], foregroundSignals[i])
		}
	}
	if f.stderr != command.ErrOrStderr() {
		t.Fatal("stderr is not the command's ErrOrStderr")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := time.Now()
	got := f.values(ctx)
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("values took %v without a recipe, want an immediate return", elapsed)
	}
	if want := systemenv.Host(goruntime.GOOS).Values(); !slices.Equal(got, want) {
		t.Fatalf("values=%q, want the host values %q", got, want)
	}

	cancelled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.refresh(cancelled)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh did not return on a cancelled context")
	}
}

// waitRecipeValues without a recipe key and without PB_RECIPE returns the installed values at once and
// never runs pb.
func TestCovR2DaemonMainWaitRecipeValuesNoRecipeReturnsImmediately(t *testing.T) {
	t.Setenv("PB_RECIPE", "")
	configPath := filepath.Join(t.TempDir(), "config.json")
	env := covR2DaemonMainSystemEnv(t, map[string]string{"API_KEY": "recipe"})
	runner, calls := covR2DaemonMainFakeRunner(nil, nil)
	var stderr bytes.Buffer

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := time.Now()
	got := waitRecipeValues(configPath, env, runner, &stderr)(ctx)
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("values took %v without a recipe, want an immediate return", elapsed)
	}
	if !slices.Equal(got, []string{"API_KEY=recipe"}) {
		t.Fatalf("values=%q, want the installed values", got)
	}
	if gotCalls := calls(); len(gotCalls) != 0 {
		t.Fatalf("runner calls=%v, want none without a recipe", gotCalls)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr=%q, want nothing", stderr.String())
	}
}

// With a recipe key, waitRecipeValues runs the machine-wide install once and returns the values that
// install put in place.
func TestCovR2DaemonMainWaitRecipeValuesInstallsForRecipe(t *testing.T) {
	t.Setenv("PB_RECIPE", "")
	configPath := covR2DaemonMainRecipeConfig(t)
	env := covR2DaemonMainSystemEnv(t, nil)
	var installErr error
	runner, calls := covR2DaemonMainFakeRunner(nil, func() {
		_, installErr = env.Install(map[string]string{"API_KEY": "recipe"}, nil)
	})
	var stderr bytes.Buffer

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := time.Now()
	got := waitRecipeValues(configPath, env, runner, &stderr)(ctx)
	if installErr != nil {
		t.Fatal(installErr)
	}
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("values took %v, want the install-then-return path", elapsed)
	}
	if !slices.Equal(got, []string{"API_KEY=recipe"}) {
		t.Fatalf("values=%q, want the values the install put in place", got)
	}
	gotCalls := calls()
	if len(gotCalls) != 1 || !slices.Equal(gotCalls[0], []string{"env", "hook", "--install", "--system"}) {
		t.Fatalf("runner calls=%v, want one env hook install", gotCalls)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr=%q, want nothing", stderr.String())
	}
}

// A failed install on a cancelled context stops waiting at once: the last installed values are returned and
// the failure is reported on stderr instead of being waited out.
func TestCovR2DaemonMainWaitRecipeValuesCancelledReportsInstallError(t *testing.T) {
	t.Setenv("PB_RECIPE", "")
	configPath := covR2DaemonMainRecipeConfig(t)
	env := covR2DaemonMainSystemEnv(t, map[string]string{"API_KEY": "before"})
	runner, calls := covR2DaemonMainFakeRunner(errors.New("hookboom"), nil)
	var stderr bytes.Buffer

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan []string, 1)
	go func() { done <- waitRecipeValues(configPath, env, runner, &stderr)(ctx) }()
	var got []string
	select {
	case got = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("values did not return after cancellation")
	}
	if !slices.Equal(got, []string{"API_KEY=before"}) {
		t.Fatalf("values=%q, want the last installed values", got)
	}
	gotCalls := calls()
	if len(gotCalls) != 1 || !slices.Equal(gotCalls[0], []string{"env", "hook", "--install", "--system"}) {
		t.Fatalf("runner calls=%v, want one env hook install attempt", gotCalls)
	}
	if text := stderr.String(); !strings.Contains(text, "pb: install the recipe ENV: hookboom") || !strings.Contains(text, "The command starts without it") {
		t.Fatalf("stderr=%q, want the install failure reported", text)
	}
}
