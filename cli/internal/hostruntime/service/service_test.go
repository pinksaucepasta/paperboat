package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type controller struct {
	applied   []bool
	removed   int
	applyErr  error
	removeErr error
}

func (c *controller) Apply(_ context.Context, _ string, upgrading bool) error {
	c.applied = append(c.applied, upgrading)
	return c.applyErr
}
func (c *controller) Remove(context.Context, string) error { c.removed++; return c.removeErr }

func executable(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX service installation filesystem semantics are not applicable on Windows")
	}
	name := "pb"
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestServiceDefinitionRejectsControlCharacters(t *testing.T) {
	_, err := New(Config{Platform: "linux", ConfigRoot: t.TempDir(), Executable: executable(t), User: "test", Group: "test", Arguments: []string{"run\nExecStart=/tmp/other"}, Environment: map[string]string{"HOME": "/home/test"}, Controller: &controller{}})
	if !errors.Is(err, ErrInvalidDefinition) {
		t.Fatalf("error=%v", err)
	}
}

func TestAccountNamesAllowSafelyPlacedDots(t *testing.T) {
	for _, value := range []string{"tester.pm", "first.last-1", "user_name"} {
		if !safeAccount(value) {
			t.Fatalf("safe account %q was rejected", value)
		}
	}
	for _, value := range []string{".user", "user.", "user..name", "user/name"} {
		if safeAccount(value) {
			t.Fatalf("unsafe account %q was accepted", value)
		}
	}
}

type commandRunner struct {
	calls       [][]string
	errAt       int
	customError error
}

func (r *commandRunner) Run(_ context.Context, name string, args ...string) error {
	call := append([]string{name}, args...)
	r.calls = append(r.calls, call)
	if r.errAt == len(r.calls) {
		if r.customError != nil {
			return r.customError
		}
		return errors.New("command failed")
	}
	return nil
}

func TestNativeControllerCommandSequences(t *testing.T) {
	runner := &commandRunner{}
	systemd := SystemdController{Runner: runner}
	if err := systemd.Apply(context.Background(), "", false); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 3 || strings.Join(runner.calls[1], " ") != "systemctl enable --now paperboat-runtime-host.service" || strings.Join(runner.calls[2], " ") != "systemctl is-active --quiet paperboat-runtime-host.service" {
		t.Fatalf("calls=%v", runner.calls)
	}
	runner = &commandRunner{}
	systemd.Runner = runner
	if err := systemd.Apply(context.Background(), "", true); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 4 || strings.Join(runner.calls[2], " ") != "systemctl restart paperboat-runtime-host.service" || strings.Join(runner.calls[3], " ") != "systemctl is-active --quiet paperboat-runtime-host.service" {
		t.Fatalf("upgrade calls=%v", runner.calls)
	}
	runner = &commandRunner{errAt: 2, customError: errors.New("Could not find service")}
	launchd := LaunchdController{Runner: runner, UID: 501}
	if err := launchd.Apply(context.Background(), "/tmp/helper.plist", true); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 5 || strings.Join(runner.calls[0], " ") != "launchctl bootout system/"+DaemonLabel || strings.Join(runner.calls[2], " ") != "launchctl bootstrap system /tmp/helper.plist" || strings.Join(runner.calls[4], " ") != "launchctl print system/"+DaemonLabel {
		t.Fatalf("calls=%v", runner.calls)
	}
	runner = &commandRunner{errAt: 3}
	if err := (SystemdController{Runner: runner}).Apply(context.Background(), "", false); err == nil {
		t.Fatal("inactive systemd service reported success")
	}
	runner = &commandRunner{errAt: 3}
	if err := (LaunchdController{Runner: runner, UID: 501}).Apply(context.Background(), "/tmp/helper.plist", false); err == nil {
		t.Fatal("inactive launchd service reported success")
	}
}

func TestSystemdRemoveIgnoresOnlyAbsentUnitReset(t *testing.T) {
	definition := filepath.Join(t.TempDir(), "paperboat.service")
	if err := os.WriteFile(definition, []byte("unit"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &commandRunner{errAt: 3}
	runnerError := &CommandError{Tool: "systemctl", Cause: errors.New("exit status 1"), Output: "Failed to reset failed state of unit paperboat.service: Unit paperboat.service not loaded."}
	runner.customError = runnerError
	if err := (SystemdController{Runner: runner}).Remove(context.Background(), definition); err != nil {
		t.Fatalf("absent unit reset error=%v", err)
	}
	if _, err := os.Stat(definition); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("definition still exists: %v", err)
	}
	runner = &commandRunner{errAt: 3, customError: &CommandError{Tool: "systemctl", Cause: errors.New("exit status 1"), Output: "Access denied"}}
	if err := (SystemdController{Runner: runner}).Remove(context.Background(), filepath.Join(t.TempDir(), "missing.service")); err == nil {
		t.Fatal("non-absent reset failure was ignored")
	}
}

func TestLaunchdControllerHandlesBootstrapTransition(t *testing.T) {
	loadedAfterError := &commandRunner{errAt: 1}
	controller := LaunchdController{Runner: loadedAfterError, UID: 501}
	if err := controller.Apply(context.Background(), "/tmp/helper.plist", false); err != nil {
		t.Fatal(err)
	}
	if len(loadedAfterError.calls) != 4 || strings.Join(loadedAfterError.calls[1], " ") != "launchctl print system/"+DaemonLabel {
		t.Fatalf("loaded-after-error calls=%v", loadedAfterError.calls)
	}

	reservedLabel := &launchdTransitionRunner{failures: 2}
	controller.Runner = reservedLabel
	if err := controller.Apply(context.Background(), "/tmp/helper.plist", false); err != nil {
		t.Fatal(err)
	}
	if len(reservedLabel.calls) != 5 || strings.Join(reservedLabel.calls[2], " ") != "launchctl bootstrap system /tmp/helper.plist" {
		t.Fatalf("reserved-label calls=%v", reservedLabel.calls)
	}
}

type launchdTransitionRunner struct {
	calls    [][]string
	failures int
}

func (r *launchdTransitionRunner) Run(_ context.Context, name string, args ...string) error {
	r.calls = append(r.calls, append([]string{name}, args...))
	if len(r.calls) <= r.failures {
		return errors.New("launchd transition in progress")
	}
	return nil
}

func TestExecRunnerReturnsBoundedNativeDiagnostics(t *testing.T) {
	tool := "/bin/sh"
	arguments := []string{"-c", "printf native-diagnostic >&2; exit 7"}
	if runtime.GOOS == "windows" {
		tool = filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
		arguments = []string{"/d", "/s", "/c", "echo native-diagnostic 1>&2 & exit /b 7"}
	}
	err := (ExecRunner{}).Run(context.Background(), tool, arguments...)
	var commandErr *CommandError
	if !errors.As(err, &commandErr) || commandErr.Tool != tool || !strings.Contains(commandErr.Output, "native-diagnostic") {
		t.Fatalf("err=%v", err)
	}
	output := &boundedCommandOutput{limit: 8}
	data := []byte("0123456789abcdef")
	if written, err := output.Write(data); err != nil || written != len(data) || output.String() != "01234567" {
		t.Fatalf("written=%d output=%q err=%v", written, output.String(), err)
	}
}
