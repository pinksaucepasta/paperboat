//go:build !windows

package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// disabledLaunchd reports the label disabled and refuses bootstrap with exit 5, as launchd does for a
// `launchctl disable` override (GO-4Q).
type disabledLaunchd struct{ calls [][]string }

func (r *disabledLaunchd) Run(ctx context.Context, name string, args ...string) error {
	_, err := r.Output(ctx, name, args...)
	return err
}

func (r *disabledLaunchd) Output(_ context.Context, name string, args ...string) (string, error) {
	r.calls = append(r.calls, append([]string{name}, args...))
	switch args[0] {
	case "print-disabled":
		return "disabled services = {\n\t\"" + DaemonLabel + "\" => disabled\n}\n", nil
	case "bootstrap":
		return "", errors.New("Bootstrap failed: 5: Input/output error")
	default:
		return "", errors.New("Could not find service in domain")
	}
}

// GO-4Q: Start and Enable must not bootstrap a label the owner disabled; they say so at once.
func TestLaunchdStartAndEnableRefuseADisabledLabel(t *testing.T) {
	for name, call := range map[string]func(LaunchdController, context.Context) error{
		"Start":  func(c LaunchdController, ctx context.Context) error { return c.Start(ctx, "/x/daemon.plist") },
		"Enable": func(c LaunchdController, ctx context.Context) error { return c.Enable(ctx, "/x/daemon.plist") },
	} {
		runner := &disabledLaunchd{}
		controller := LaunchdController{Runner: runner, UID: 502, Label: DaemonLabel}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		begin := time.Now()
		err := call(controller, ctx)
		cancel()
		if !errors.Is(err, ErrServiceDisabled) {
			t.Fatalf("%s: err=%v calls=%v", name, err, runner.calls)
		}
		if elapsed := time.Since(begin); elapsed > time.Second {
			t.Fatalf("%s: took %v", name, elapsed)
		}
		for _, c := range runner.calls {
			if strings.Join(c, " ") != "" && c[1] == "bootstrap" {
				t.Fatalf("%s: bootstrapped a disabled label: %v", name, runner.calls)
			}
		}
	}
}

// loadedDisabledLaunchd is a disabled label that is still loaded and running: a baseline being restored.
type loadedDisabledLaunchd struct{ disabledLaunchd }

func (r *loadedDisabledLaunchd) Run(ctx context.Context, name string, args ...string) error {
	_, err := r.Output(ctx, name, args...)
	return err
}

func (r *loadedDisabledLaunchd) Output(ctx context.Context, name string, args ...string) (string, error) {
	switch args[0] {
	case "print":
		r.calls = append(r.calls, append([]string{name}, args...))
		return "state = running\nactive count = 1\npid = 42\n", nil
	case "kickstart":
		r.calls = append(r.calls, append([]string{name}, args...))
		return "", nil
	}
	return r.disabledLaunchd.Output(ctx, name, args...)
}

// The GO-4Q refusal is only for a label launchd would not bootstrap: a disabled label that is still loaded starts
// and enables as before.
func TestLaunchdStartAndEnableKeepALoadedDisabledLabel(t *testing.T) {
	for name, call := range map[string]func(LaunchdController, context.Context) error{
		"Start":  func(c LaunchdController, ctx context.Context) error { return c.Start(ctx, "/x/daemon.plist") },
		"Enable": func(c LaunchdController, ctx context.Context) error { return c.Enable(ctx, "/x/daemon.plist") },
	} {
		runner := &loadedDisabledLaunchd{}
		controller := LaunchdController{Runner: runner, UID: 502, Label: DaemonLabel}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := call(controller, ctx)
		cancel()
		if err != nil {
			t.Fatalf("%s: err=%v calls=%v", name, err, runner.calls)
		}
	}
}
