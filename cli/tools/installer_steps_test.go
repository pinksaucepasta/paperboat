//go:build !windows

package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// stepHelpers extracts install.sh's step helpers so each output mode can run without downloading anything.
func stepHelpers(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	start, end := strings.Index(text, "# BEGIN step helpers"), strings.Index(text, "# END step helpers")
	if start < 0 || end < start {
		t.Fatal("install.sh step helpers not found")
	}
	path := filepath.Join(t.TempDir(), "steps.sh")
	if err := os.WriteFile(path, []byte(text[start:end]), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runStepShell(t *testing.T, shell, helpers string, env []string, script string) string {
	t.Helper()
	command := exec.Command(shell, "-c", `. "$0"; set -eu; step_setup; `+script, helpers)
	command.Env = append([]string{"PATH=" + os.Getenv("PATH")}, env...)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", shell, err, output)
	}
	return string(output)
}

// stepUntil returns a step command that runs until the step's own output (stderr, captured in $STEP_OUT) contains
// text, so a test waits for the frames it checks instead of guessing how many a fixed sleep allows on a busy host.
func stepUntil(text string) string {
	return `sh -c 'until grep -q "$1" "$STEP_OUT"; do sleep 0.05; done' _ '` + text + `'`
}

// runCapturedStep runs script with stderr going to $STEP_OUT (read by stepUntil) and returns that output.
func runCapturedStep(t *testing.T, shell, helpers string, env []string, script string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "step.out")
	runStepShell(t, shell, helpers, append(env, "STEP_OUT="+out), `exec 2>"$STEP_OUT"; `+script)
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The curl installer looked frozen during long steps (2026.12.01.1). Each waiting step must show live progress:
// braille frames on a UTF-8 terminal, | / - \ on another terminal, and plain "still waiting" lines without a
// terminal, in every POSIX shell the installer meets. Each step runs until the output being checked has appeared
// (no fixed sleeps: a loaded macOS runner drew only one frame in 0.4 s), and the elapsed seconds are matched as
// any number, since a step can start just before a second boundary. For the same reason (whole-second clock, a
// 1 s cadence here) a quick step may show one "still waiting" tick, so the Verifying step allows it.
func TestShellInstallerStepsShowLiveProgress(t *testing.T) {
	helpers := stepHelpers(t)
	shells := []string{"sh"}
	for _, candidate := range []string{"dash", "bash", "zsh"} {
		if _, err := exec.LookPath(candidate); err == nil {
			shells = append(shells, candidate)
		}
	}
	for _, shell := range shells {
		utf8 := runCapturedStep(t, shell, helpers, []string{"PB_INSTALL_STEP_TTY=1", "LANG=en_US.UTF-8"}, `run_step "Downloading Paperboat" `+stepUntil("⠙"))
		if !regexp.MustCompile(`^\r\x1b\[2K  \[⠋\] Downloading Paperboat \(\d+s\)\r\x1b\[2K  \[⠙\]`).MatchString(utf8) || !regexp.MustCompile(`\r\x1b\[2K  \[ok\] Downloading Paperboat \(\d+s\)\n$`).MatchString(utf8) {
			t.Fatalf("%s UTF-8 terminal output = %q", shell, utf8)
		}
		ascii := runCapturedStep(t, shell, helpers, []string{"PB_INSTALL_STEP_TTY=1", "LC_ALL=C", "LANG=en_US.UTF-8"}, `run_step "Downloading Paperboat" `+stepUntil(`\[/\]`))
		if !strings.Contains(ascii, "  [|] Downloading Paperboat") || !strings.Contains(ascii, "  [/] Downloading") || strings.Contains(ascii, "⠋") {
			t.Fatalf("%s non-UTF-8 terminal output = %q", shell, ascii)
		}
		plain := runCapturedStep(t, shell, helpers, []string{"PB_INSTALL_STEP_TTY=0", "PB_INSTALL_STEP_EVERY=1", "LANG=en_US.UTF-8"}, `run_step "Downloading Paperboat" `+stepUntil("still waiting")+`; run_step "Verifying" false || echo "status $?" >&2`)
		if !regexp.MustCompile(`^Downloading Paperboat\.\.\.\n(  still waiting \(\d+s\)\n)+  ok \(\d+s\)\nVerifying\.\.\.\n(  still waiting \(\d+s\)\n)*  failed \(\d+s\)\nstatus 1\n$`).MatchString(plain) {
			t.Fatalf("%s non-terminal output = %q", shell, plain)
		}
		if strings.ContainsAny(plain, "\r\x1b") {
			t.Fatalf("%s non-terminal output has control characters: %q", shell, plain)
		}
	}
}
