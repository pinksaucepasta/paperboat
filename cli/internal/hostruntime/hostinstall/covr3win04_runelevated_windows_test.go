//go:build windows

package hostinstall

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

const (
	covR3win04HelperModeEnv      = "COVR3WIN04_HELPER_MODE"
	covR3win04HelperResultEnv    = "COVR3WIN04_HELPER_RESULT"
	covR3win04HelperModeRecord   = "record"
	covR3win04HelperModeFailLong = "fail-long"
	covR3win04HelperSentinel     = "SENTINEL_BEYOND_256"
)

// TestCovR3Win04RunUnelevatedHelper is a re-exec helper, not a standalone
// test: without the mode env var it returns silently (the managedssh
// executor-helper precedent), so it never skips and needs no skip-allowlist
// line. Under runUnelevated it records this child's token facts to the
// result file, or prints a >256-byte line past the truncation bound and
// exits 1.
func TestCovR3Win04RunUnelevatedHelper(t *testing.T) {
	mode := os.Getenv(covR3win04HelperModeEnv)
	if mode == "" {
		return
	}
	if mode == covR3win04HelperModeFailLong {
		fmt.Fprint(os.Stdout, strings.Repeat("A", 300)+covR3win04HelperSentinel+"\n")
		os.Exit(1)
	}
	token := windows.GetCurrentProcessToken()
	user, err := token.GetTokenUser()
	if err != nil {
		fmt.Fprintln(os.Stdout, err)
		os.Exit(3)
	}
	administrators, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		fmt.Fprintln(os.Stdout, err)
		os.Exit(3)
	}
	var impersonation windows.Token
	if err := windows.DuplicateTokenEx(token, windows.TOKEN_QUERY, nil, windows.SecurityIdentification, windows.TokenImpersonation, &impersonation); err != nil {
		fmt.Fprintln(os.Stdout, err)
		os.Exit(3)
	}
	member, err := impersonation.IsMember(administrators)
	impersonation.Close()
	if err != nil {
		fmt.Fprintln(os.Stdout, err)
		os.Exit(3)
	}
	record := fmt.Sprintf("elevated=%t admin=%t sid=%s\n", token.IsElevated(), member, user.User.Sid.String())
	if err := os.WriteFile(os.Getenv(covR3win04HelperResultEnv), []byte(record), 0o600); err != nil {
		fmt.Fprintln(os.Stdout, err)
		os.Exit(4)
	}
	os.Exit(0)
}

// The helper child of runUnelevated runs unelevated as this account: not
// elevated, not an acting Administrator, same user SID as the parent. On an
// unelevated runner a dropped Token field is indistinguishable, so this
// needs the win-test-exec elevated pass to prove the drop (see the
// elevated_tests.txt line reported with this change).
func TestCovR3Win04RunUnelevatedRunsHelperWithoutElevation(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	resultPath := filepath.Join(t.TempDir(), "token.txt")
	t.Setenv(covR3win04HelperModeEnv, covR3win04HelperModeRecord)
	t.Setenv(covR3win04HelperResultEnv, resultPath)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := runUnelevated(ctx, executable, "-test.run=^TestCovR3Win04RunUnelevatedHelper$"); err != nil {
		t.Fatalf("runUnelevated helper: %v", err)
	}
	data, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("elevated=false admin=false sid=%s\n", user.User.Sid.String())
	if string(data) != want {
		t.Fatalf("child token = %q, want %q", data, want)
	}
}

// A failing helper's output reaches the caller bounded to its first 256
// bytes: the 257th byte and the sentinel past the bound must not appear.
func TestCovR3Win04RunUnelevatedFailureCarriesOnlyTheFirst256OutputBytes(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(covR3win04HelperModeEnv, covR3win04HelperModeFailLong)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	err = runUnelevated(ctx, executable, "-test.run=^TestCovR3Win04RunUnelevatedHelper$")
	if err == nil {
		t.Fatal("a failing helper was reported as success")
	}
	message := err.Error()
	if !strings.Contains(message, strings.Repeat("A", 256)) {
		t.Fatalf("error lost the first 256 output bytes: %q", message)
	}
	if strings.Contains(message, strings.Repeat("A", 257)) {
		t.Fatalf("error carries output past 256 bytes: %q", message)
	}
	if strings.Contains(message, covR3win04HelperSentinel) {
		t.Fatalf("error carries the sentinel past 256 bytes: %q", message)
	}
}
