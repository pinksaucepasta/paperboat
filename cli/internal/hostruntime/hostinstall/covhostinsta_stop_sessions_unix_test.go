//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// covHostInstACurrentRecord is the install record for the account running this test, so the real
// runAsLoginUser accepts it and, as a non-root caller, runs the binary as this account.
func covHostInstACurrentRecord(t *testing.T) statedir.Install {
	t.Helper()
	account, err := user.LookupId(strconv.Itoa(os.Getuid()))
	if err != nil || account.Username == "" {
		t.Skip("the test account is not in the account database:", err)
	}
	uid, uidErr := strconv.Atoi(account.Uid)
	gid, gidErr := strconv.Atoi(account.Gid)
	if uidErr != nil || gidErr != nil {
		t.Skip("the test account has no numeric uid/gid")
	}
	return statedir.Install{LoginUser: account.Username, UID: uid, GID: gid, Home: account.HomeDir}
}

func covHostInstAWriteScript(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "pb")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// A recorded login user that no longer exists has no sessions to stop: the uninstall must not fail on it
// (and the binary must not run), because there is nobody left whose terminal owners could hold a socket.
func TestCovHostInstAStopSessionsSkipsAGoneUser(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	binary := covHostInstAWriteScript(t, dir, "printf ran > "+marker+"\nexit 1\n")
	stop := stopSessionsAsLoginUser(binary)
	if err := stop(context.Background(), statedir.Install{LoginUser: "gone-user", UID: 424242, GID: 424242}); err != nil {
		t.Fatalf("a gone login user failed the sessions stop: %v", err)
	}
	if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the binary ran for a gone login user (marker stat: %v)", err)
	}
}

// An already-removed binary has no sessions to stop either. The record names a live user, so only the
// missing-binary branch of stopSessionsAsLoginUser can swallow this error.
func TestCovHostInstAStopSessionsSkipsAMissingBinary(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "no-such-pb")
	stop := stopSessionsAsLoginUser(binary)
	if err := stop(context.Background(), covHostInstACurrentRecord(t)); err != nil {
		t.Fatalf("a missing binary failed the sessions stop: %v", err)
	}
}

// A real failure to stop the sessions must surface: uninstall reports it instead of removing state under
// terminal owners that are still running. The script also records its arguments.
func TestCovHostInstAStopSessionsPropagatesAFailure(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "args")
	body := "printf '%s' \"$*\" > " + marker + "\n" +
		"printf sessions-stop-refused >&2\nexit 1\n"
	binary := covHostInstAWriteScript(t, dir, body)
	stop := stopSessionsAsLoginUser(binary)
	err := stop(context.Background(), covHostInstACurrentRecord(t))
	if err == nil {
		t.Fatal("a failing sessions stop was swallowed")
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		t.Fatalf("sessions stop error = %v, want the script's exit status 1", err)
	}
	if !strings.Contains(err.Error(), "sessions-stop-refused") || !strings.Contains(err.Error(), "daemon __sessions --stop") {
		t.Fatalf("sessions stop error %v hides the script's refusal or the command that ran", err)
	}
	if args, err := os.ReadFile(marker); err != nil || string(args) != "daemon __sessions --stop" {
		t.Fatalf("the binary ran with %q (read: %v), want the sessions-stop arguments", args, err)
	}
}

func TestCovHostInstAStopSessionsRunsTheBinaryWithTheStopArguments(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "args")
	binary := covHostInstAWriteScript(t, dir, "printf '%s' \"$*\" > "+marker+"\n")
	stop := stopSessionsAsLoginUser(binary)
	if err := stop(context.Background(), covHostInstACurrentRecord(t)); err != nil {
		t.Fatalf("stopping the sessions failed: %v", err)
	}
	if args, err := os.ReadFile(marker); err != nil || string(args) != "daemon __sessions --stop" {
		t.Fatalf("the binary ran with %q (read: %v), want the sessions-stop arguments", args, err)
	}
}
