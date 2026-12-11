//go:build !windows

package adminclient

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

func covAdminAPIWriteFakeSudo(t *testing.T, dir, argv string, exitCode int) {
	t.Helper()
	script := fmt.Sprintf("#!/bin/sh\necho \"$@\" > '%s'\nexit %d\n", argv, exitCode)
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

// RunElevated's own logic over escalate: a successful elevated re-run maps to nil so the caller continues, a
// failed re-run comes back as RerunExit with its code, and with nobody to answer the prompt no re-run happens
// and a *Refusal names the exact command instead.
func TestCovAdminAPIRunElevatedMapsSuccessfulRerunToNil(t *testing.T) {
	attached, prompt, originalLookPath := terminalAttached, promptAvailable, lookPath
	t.Cleanup(func() { terminalAttached, promptAvailable, lookPath = attached, prompt, originalLookPath })
	terminalAttached, promptAvailable = func() bool { return true }, func() bool { return true }

	dir := t.TempDir()
	argv := filepath.Join(dir, "argv")
	covAdminAPIWriteFakeSudo(t, dir, argv, 0)
	lookPath = func(string) (string, error) { return filepath.Join(dir, "sudo"), nil }

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	args := []string{"service", "start"}
	if err := RunElevated(ctx, args); err != nil {
		t.Fatalf("a re-run that exits 0 must map to nil, got %v", err)
	}
	ran, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(ran)); !strings.HasPrefix(got, "-- /") || !strings.HasSuffix(got, " service start") {
		t.Fatalf("sudo ran %q, want -- <absolute pb> service start", got)
	}

	covAdminAPIWriteFakeSudo(t, dir, argv, 3)
	err = RunElevated(ctx, args)
	var exit RerunExit
	if !errors.As(err, &exit) || exit.Code != 3 {
		t.Fatalf("a re-run that exits 3 must come back as RerunExit{3}, got %v", err)
	}

	// Nobody at a terminal: nothing is re-run, and the refusal names the exact elevated command.
	if err := os.Remove(argv); err != nil {
		t.Fatal(err)
	}
	terminalAttached = func() bool { return false }
	err = RunElevated(ctx, args)
	var refusal *Refusal
	var roleErr *adminapi.RoleError
	if !errors.As(err, &refusal) || !errors.As(err, &roleErr) || roleErr.Need != adminapi.RoleAdmin {
		t.Fatalf("want an admin *Refusal, got %#v", err)
	}
	if _, statErr := os.Stat(argv); !os.IsNotExist(statErr) {
		t.Fatalf("a non-interactive RunElevated must not re-run, stat err %v", statErr)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if resolved, err := filepath.EvalSymlinks(executable); err == nil {
		executable = resolved
	}
	if executable, err = filepath.Abs(executable); err != nil {
		t.Fatal(err)
	}
	if want := Command(runtime.GOOS, executable, args); !strings.Contains(refusal.Message, want) {
		t.Fatalf("refusal %q does not name %q", refusal.Message, want)
	}
}
