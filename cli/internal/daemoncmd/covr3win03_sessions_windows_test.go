//go:build windows

package daemoncmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	covR3win03SessionsHelperEnv = "COVR3WIN03_SESSIONS_HELPER"
	covR3win03SessionsReportEnv = "COVR3WIN03_SESSIONS_REPORT"
)

// init intercepts the re-executed test binary when startSessionsDetached launches it as
// `pb daemon __sessions`: it records its pid and argv instead of running the test suite.
// It runs before TestMain, and only in a child the tests below spawn with these variables set.
func init() {
	if os.Getenv(covR3win03SessionsHelperEnv) != "1" {
		return
	}
	if len(os.Args) != 3 || os.Args[1] != "daemon" || os.Args[2] != "__sessions" {
		return
	}
	report := os.Getenv(covR3win03SessionsReportEnv)
	if report == "" {
		return
	}
	body := fmt.Sprintf("pid=%d\nargs=%s\n", os.Getpid(), strings.Join(os.Args[1:], "\n"))
	_ = os.WriteFile(report, []byte(body), 0o600)
	time.Sleep(10 * time.Second) // the parent test kills this child; the bound only ends an orphan
	os.Exit(0)
}

func covR3win03WaitSessionsReport(t *testing.T, path string) string {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		data, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(data), "__sessions") {
			return string(data)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("report file %s never appeared", path)
	return ""
}

// startSessionsDetached must exec `pb daemon __sessions` detached, return promptly while that
// process sleeps, and pass exactly those arguments.
func TestCovR3Win03StartSessionsDetachedRunsDetachedOnWindows(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	reportPath := filepath.Join(t.TempDir(), "report.txt")
	t.Setenv(covR3win03SessionsHelperEnv, "1")
	t.Setenv(covR3win03SessionsReportEnv, reportPath)

	started := time.Now()
	if err := startSessionsDetached(context.Background(), executable); err != nil {
		t.Fatalf("startSessionsDetached: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("startSessionsDetached took %s while the child sleeps; want a prompt return", elapsed)
	}

	content := covR3win03WaitSessionsReport(t, reportPath)
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("child report = %q, want pid plus the two arguments", content)
	}
	childPID, err := strconv.Atoi(strings.TrimPrefix(lines[0], "pid="))
	if err != nil || childPID <= 0 {
		t.Fatalf("child pid line %q: %v", lines[0], err)
	}
	t.Cleanup(func() {
		if process, err := os.FindProcess(childPID); err == nil {
			_ = process.Kill()
		}
	})
	if lines[1] != "daemon" || lines[2] != "__sessions" {
		t.Fatalf("child args = %q, want %q", strings.Join(lines[1:], "\n"), "daemon\n__sessions")
	}
}

// A missing executable surfaces the Start failure instead of being swallowed.
func TestCovR3Win03StartSessionsDetachedSurfacesStartFailureOnWindows(t *testing.T) {
	err := startSessionsDetached(context.Background(), filepath.Join(t.TempDir(), "missing-pb"))
	if err == nil || (!errors.Is(err, os.ErrNotExist) && !strings.Contains(err.Error(), "missing-pb")) {
		t.Fatalf("err = %v, want the failed Start naming the missing executable", err)
	}
}
