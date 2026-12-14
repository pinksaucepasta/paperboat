//go:build windows && paperboat_native_e2e

package hostruntimecmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"golang.org/x/sys/windows"
)

// Run by tools/windows-s4u-qualification.ps1 as LocalSystem (a scheduled task) with a throwaway local user that has no session.
var (
	sessionsOwnerSIDFlag = flag.String("s4u-owner-sid", "", "SID of the throwaway login user")
	sessionsStateFlag    = flag.String("s4u-state", "", "absolute directory used as the state root of the test")
)

const sessionsStandInPrefix = "SESSIONS-STAND-IN "

// The sessions process is `pb daemon __sessions`; this test binary is started with those arguments by StartSessions, so it
// answers as the sessions process would be seen from outside: it states the account it runs as and stays alive for a while.
func init() {
	if len(os.Args) != 3 || os.Args[1] != "daemon" || os.Args[2] != "__sessions" {
		return
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		fmt.Fprintln(os.Stderr, "no token user:", err)
		os.Exit(1)
	}
	fmt.Printf("%spid=%d sid=%s\n", sessionsStandInPrefix, os.Getpid(), user.User.Sid.String())
	time.Sleep(3 * time.Minute) // the test ends it; this only bounds a test that died
	os.Exit(0)
}

// TestNativeStartSessionsRunsAsTheUser: paperboatd (LocalSystem here) starts the sessions process for the install's login user
// through windowsPlatform.StartSessions. The process must run as exactly that user's SID (not SYSTEM), outlive the start (it
// is broken away, nothing holds it), and write its output to root\logs\sessions.log.
func TestNativeStartSessionsRunsAsTheUser(t *testing.T) {
	owner, state := *sessionsOwnerSIDFlag, *sessionsStateFlag
	sid, err := windows.StringToSid(owner)
	if err != nil || !filepath.IsAbs(state) || filepath.Clean(state) != state {
		t.Fatal("-s4u-owner-sid and a clean absolute -s4u-state are required")
	}
	if system, err := windows.GetCurrentProcessToken().GetTokenUser(); err != nil || !system.User.Sid.IsWellKnown(windows.WinLocalSystemSid) {
		t.Fatalf("the test must run as LocalSystem like paperboatd: %v", err)
	}
	account, _, _, err := sid.LookupAccount("")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(localtestroot.EnvName, state)
	logPath := windowsChildLog("sessions")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(statedir.RootDir(), "logs", "sessions.log"); logPath != want {
		t.Fatalf("the sessions log is %s, want %s", logPath, want)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	platform := &windowsPlatform{executable: executable}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := platform.StartSessions(ctx, statedir.Install{SID: owner, LoginUser: account}); err != nil {
		t.Fatalf("StartSessions: %v", err)
	}

	var pid uint32
	var reported string
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		body, _ := os.ReadFile(logPath)
		if _, line, found := strings.Cut(string(body), sessionsStandInPrefix); found {
			line, _, _ = strings.Cut(line, "\n")
			var gotSID string
			if _, err := fmt.Sscanf(strings.TrimSpace(line), "pid=%d sid=%s", &pid, &gotSID); err == nil {
				reported = gotSID
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the sessions process wrote nothing to %s", logPath)
		}
	}
	defer terminateProcess(t, pid)
	if reported != owner {
		t.Fatalf("the sessions process says it runs as %s, want the user %s", reported, owner)
	}
	// And from outside: the process's own token, not what it claims.
	if got, err := processUserSID(pid); err != nil || got != owner {
		t.Fatalf("the sessions process token is %q (%v), want the user %s", got, err, owner)
	}
}

func processUserSID(pid uint32) (string, error) {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(process)
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		return "", err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return "", err
	}
	return user.User.Sid.String(), nil
}

// terminateProcess ends the sessions process (it was started broken away: no job ends it) and waits until it is gone.
func terminateProcess(t *testing.T, pid uint32) {
	t.Helper()
	process, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return
		}
		t.Errorf("open the sessions process %d to end it: %v", pid, err)
		return
	}
	defer windows.CloseHandle(process)
	_ = windows.TerminateProcess(process, 1)
	if event, err := windows.WaitForSingleObject(process, 15000); err != nil || event != windows.WAIT_OBJECT_0 {
		t.Errorf("the sessions process %d did not end: %v", pid, err)
	}
}
