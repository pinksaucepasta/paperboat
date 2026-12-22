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
	covR3win04HelperModeArg      = "covr3win04-helper-mode"
	covR3win04HelperResultArg    = "covr3win04-helper-result"
	covR3win04HelperModeRecord   = "record"
	covR3win04HelperModeFailLong = "fail-long"
	covR3win04HelperSentinel     = "SENTINEL_BEYOND_256"
)

// covR3win04HelperFail reports a record-mode helper failure through the
// result file given in argv and exits code: a child started with
// SysProcAttr.Token gets no usable inherited stdio to rely on, and a bare
// exit status (the old exit 3 with one stdout line) did not say which step
// failed. The file is under the parent's t.TempDir, writable by this same
// user under the unelevated token.
func covR3win04HelperFail(resultPath, step string, err error, code int) {
	if resultPath != "" {
		_ = os.WriteFile(resultPath, []byte(fmt.Sprintf("step=%s err=%v\n", step, err)), 0o600)
	}
	os.Exit(code)
}

// TestCovR3Win04RunUnelevatedHelper is a re-exec helper, not a standalone
// test: without the mode argument it returns silently (the managedssh
// executor-helper precedent), so it never skips and needs no skip-allowlist
// line. Under runUnelevated it records this child's token facts to the
// result file, or prints a >256-byte line past the truncation bound and
// exits 1. Mode and result ride in argv after "--", never in the
// environment: runUnelevated sets SysProcAttr.Token and no Cmd.Env
// (home_cleanup_windows.go), so os/exec builds the child's environment
// from the token user's profile block, dropping the parent's variables.
// The record mode opens a real process token (TOKEN_QUERY|TOKEN_DUPLICATE)
// instead of querying the GetCurrentProcessToken pseudo handle: that path
// failed in this child with ERROR_INVALID_HANDLE ("The handle is invalid.",
// exit 3) while the same calls succeed on a real handle in-process
// (unelevatedToken in home_cleanup_windows.go opens one the same way).
func TestCovR3Win04RunUnelevatedHelper(t *testing.T) {
	var mode, resultPath string
	for _, arg := range os.Args[1:] {
		if value, ok := strings.CutPrefix(arg, covR3win04HelperModeArg+"="); ok {
			mode = value
		}
		if value, ok := strings.CutPrefix(arg, covR3win04HelperResultArg+"="); ok {
			resultPath = value
		}
	}
	if mode == "" {
		return
	}
	if mode == covR3win04HelperModeFailLong {
		fmt.Fprint(os.Stdout, strings.Repeat("A", 300)+covR3win04HelperSentinel+"\n")
		os.Exit(1)
	}
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY|windows.TOKEN_DUPLICATE, &token); err != nil {
		covR3win04HelperFail(resultPath, "open-process-token", err, 3)
	}
	user, err := token.GetTokenUser()
	if err != nil {
		covR3win04HelperFail(resultPath, "token-user", err, 3)
	}
	administrators, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		covR3win04HelperFail(resultPath, "administrators-sid", err, 3)
	}
	var impersonation windows.Token
	if err := windows.DuplicateTokenEx(token, windows.TOKEN_QUERY, nil, windows.SecurityIdentification, windows.TokenImpersonation, &impersonation); err != nil {
		covR3win04HelperFail(resultPath, "duplicate-token", err, 3)
	}
	member, err := impersonation.IsMember(administrators)
	impersonation.Close()
	if err != nil {
		covR3win04HelperFail(resultPath, "is-member", err, 3)
	}
	record := fmt.Sprintf("elevated=%t admin=%t sid=%s\n", token.IsElevated(), member, user.User.Sid.String())
	if err := os.WriteFile(resultPath, []byte(record), 0o600); err != nil {
		covR3win04HelperFail(resultPath, "write-result", err, 4)
	}
	_ = token.Close()
	os.Exit(0)
}

// The helper child of runUnelevated runs unelevated as this account: not
// elevated, not an acting Administrator, same user SID as the parent. On an
// unelevated runner a dropped Token field is indistinguishable, so this
// needs the win-test-exec elevated pass to prove the drop (see the
// elevated_tests.txt line reported with this change).
func TestCovR3Win04RunUnelevatedRunsHelperWithoutElevation(t *testing.T) {
	if allowed, err := checkAdministrator(); err != nil {
		t.Fatal(err)
	} else if !allowed {
		t.Skip("elevated Windows runner required")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	resultPath := filepath.Join(t.TempDir(), "token.txt")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := runUnelevated(ctx, executable,
		"-test.run=^TestCovR3Win04RunUnelevatedHelper$", "--",
		covR3win04HelperModeArg+"="+covR3win04HelperModeRecord,
		covR3win04HelperResultArg+"="+resultPath); err != nil {
		detail, _ := os.ReadFile(resultPath)
		t.Fatalf("runUnelevated helper: %v (result file: %q)", err, detail)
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
	if allowed, err := checkAdministrator(); err != nil {
		t.Fatal(err)
	} else if !allowed {
		t.Skip("elevated Windows runner required")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, err = runUnelevated(ctx, executable,
		"-test.run=^TestCovR3Win04RunUnelevatedHelper$", "--",
		covR3win04HelperModeArg+"="+covR3win04HelperModeFailLong)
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
