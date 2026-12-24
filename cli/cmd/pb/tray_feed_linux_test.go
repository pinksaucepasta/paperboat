//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakePkexec puts a pkexec script first (and only) on PATH: it records its arguments, one per line, says say and
// exits with code.
func fakePkexec(t *testing.T, say string, code string) (argsFile string) {
	t.Helper()
	dir := t.TempDir()
	argsFile = filepath.Join(dir, "args")
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\" >> \"$PKEXEC_ARGS\"; done\nprintf '%s\\n' \"$PKEXEC_SAY\"\nexit \"$PKEXEC_EXIT\"\n"
	if err := os.WriteFile(filepath.Join(dir, "pkexec"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("PKEXEC_ARGS", argsFile)
	t.Setenv("PKEXEC_SAY", say)
	t.Setenv("PKEXEC_EXIT", code)
	return argsFile
}

func TestTrayElevatedRunsPbThroughPolkitWithEachArgumentIntact(t *testing.T) {
	argsFile := fakePkexec(t, "", "0")
	executable := "/opt/odd dir/pb; touch x"
	if err := trayElevated(t.Context(), executable, "trust"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(data), executable+"\ntrust\n"; got != want {
		t.Fatalf("pkexec got arguments %q, want %q (one word each, no shell)", got, want)
	}
}

func TestTrayElevatedReportsTheLastLineWhenThePromptIsRefused(t *testing.T) {
	fakePkexec(t, "Error executing command as another user: Not authorized\nThis incident has been reported.", "127")
	err := trayElevated(t.Context(), "/usr/bin/pb", "trust")
	if err == nil || err.Error() != "This incident has been reported." {
		t.Fatalf("error %v, want the last line of what the prompt said", err)
	}
	fakePkexec(t, "", "126") // cancelled without a word
	if err := trayElevated(t.Context(), "/usr/bin/pb", "trust"); err == nil || !strings.Contains(err.Error(), "126") {
		t.Fatalf("a cancelled prompt = %v, want the exit status", err)
	}
}

func TestTrayElevatedWithoutPolkitTellsTheUserTheCommand(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	err := trayElevated(t.Context(), "/usr/bin/pb", "trust")
	if err == nil || !strings.Contains(err.Error(), "run `pb trust`") {
		t.Fatalf("error %v, want the command to run in a terminal", err)
	}
}
