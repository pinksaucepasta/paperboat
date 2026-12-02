//go:build !windows

package daemoncmd

import (
	"bytes"
	"context"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestForegroundChildHelper is the child process of the tests below.
func TestForegroundChildHelper(t *testing.T) {
	switch os.Getenv("PB_FOREGROUND_CHILD") {
	case "env":
		if os.Getenv("API_KEY") != "recipe" || os.Getenv("SET_BY_DOCKER") != "docker" {
			os.Exit(3)
		}
		os.Exit(7)
	case "signal":
		stop := make(chan os.Signal, 1)
		signalNotify(stop)
		_, _ = os.Stdout.WriteString("ready\n")
		<-stop
		os.Exit(42)
	}
}

func childCommand(mode string) []string {
	return []string{os.Args[0], "-test.run=^TestForegroundChildHelper$"}
}

// The command gets the recipe values (a value set on the container wins), its exit code is pb's,
// and the Paperboat service is stopped after it.
func TestForegroundChildEnvironmentAndExitCode(t *testing.T) {
	t.Setenv("PB_FOREGROUND_CHILD", "env")
	t.Setenv("SET_BY_DOCKER", "docker")
	serviceStopped := make(chan struct{})
	code := foregroundChild{
		argv:    childCommand("env"),
		service: func(ctx context.Context) int { <-ctx.Done(); close(serviceStopped); return 0 },
		values:  func(context.Context) []string { return []string{"API_KEY=recipe", "SET_BY_DOCKER=recipe"} },
		stderr:  &bytes.Buffer{},
		signals: foregroundSignals,
	}.run(context.Background())
	if code != 7 {
		t.Fatalf("exit code %d, want the child's 7 (3 = environment wrong)", code)
	}
	select {
	case <-serviceStopped:
	case <-time.After(5 * time.Second):
		t.Fatal("service not stopped")
	}
}

// A stop signal to pb reaches the command, and the command's own exit code is returned.
func TestForegroundChildForwardsSignals(t *testing.T) {
	t.Setenv("PB_FOREGROUND_CHILD", "signal")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = w
	t.Cleanup(func() { os.Stdout = oldStdout })
	done := make(chan int, 1)
	go func() {
		done <- foregroundChild{
			argv:    childCommand("signal"),
			service: func(ctx context.Context) int { <-ctx.Done(); return 0 },
			values:  func(context.Context) []string { return nil },
			stderr:  &bytes.Buffer{},
			signals: []os.Signal{syscall.SIGUSR1},
		}.run(context.Background())
	}()
	buf := make([]byte, 6)
	if _, err := r.Read(buf); err != nil || !strings.HasPrefix(string(buf), "ready") {
		t.Fatalf("child not ready: %q %v", buf, err)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 42 {
			t.Fatalf("exit code %d, want 42", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("signal not forwarded")
	}
}
