//go:build windows && paperboat_native_e2e

package hostruntimecmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"golang.org/x/sys/windows"
)

// Run by cli/tools/windows-s4u-qualification.ps1 as LocalSystem (a scheduled task) with a throwaway local user that has no session.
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
	account, domain, _, err := sid.LookupAccount("")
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
	defer func() { terminateProcess(t, pid) }()
	if reported != owner {
		t.Fatalf("the sessions process says it runs as %s, want the user %s", reported, owner)
	}
	// And from outside: the process's own token, not what it claims.
	if got, err := processUserSID(pid); err != nil || got != owner {
		t.Fatalf("the sessions process token is %q (%v), want the user %s", got, err, owner)
	}
	// Duplicate the stand-in's token while it lives, end it, then unload the profile StartSessions
	// deliberately leaves loaded (its breakaway child never unloads, user_child_windows.go). The
	// profile service keeps that load reference after this test process exits, so the qualification
	// cleanup can neither unload HKU\<sid> (reg unload: access denied) nor delete the profile
	// (sharing violation) until the extra references are unloaded here.
	token, err := sessionsStandInToken(pid)
	if err != nil {
		t.Fatalf("duplicate the sessions process token to unload its profile: %v", err)
	}
	defer token.Close()
	terminateProcess(t, pid)
	pid = 0
	unloadLeakedSessionsProfile(t, token, account, domain, owner)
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

// sessionsStandInToken duplicates the stand-in process's token as a primary token of the owner.
func sessionsStandInToken(pid uint32) (windows.Token, error) {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(process)
	var source windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY, &source); err != nil {
		return 0, err
	}
	defer source.Close()
	var primary windows.Token
	access := uint32(windows.TOKEN_ASSIGN_PRIMARY | windows.TOKEN_DUPLICATE | windows.TOKEN_IMPERSONATE | windows.TOKEN_QUERY | windows.TOKEN_ADJUST_DEFAULT | windows.TOKEN_ADJUST_SESSIONID | windows.TOKEN_ADJUST_PRIVILEGES)
	if err := windows.DuplicateTokenEx(source, access, nil, windows.SecurityImpersonation, windows.TokenPrimary, &primary); err != nil {
		return 0, err
	}
	return primary, nil
}

type sessionsProfileInfo struct {
	Size        uint32
	Flags       uint32
	UserName    *uint16
	ProfilePath *uint16
	DefaultPath *uint16
	ServerName  *uint16
	PolicyPath  *uint16
	Profile     windows.Handle
}

var (
	procSessionsAdjustTokenPrivileges = windows.NewLazySystemDLL("advapi32.dll").NewProc("AdjustTokenPrivileges")
	procSessionsLoadUserProfile       = windows.NewLazySystemDLL("userenv.dll").NewProc("LoadUserProfileW")
	procSessionsUnloadUserProfile     = windows.NewLazySystemDLL("userenv.dll").NewProc("UnloadUserProfile")
	procSessionsRegOpenKeyEx          = windows.NewLazySystemDLL("advapi32.dll").NewProc("RegOpenKeyExW")
)

// loadSessionsProfile loads the owner's profile for token (one more load reference) and returns its key handle.
func loadSessionsProfile(token windows.Token, account, domain string) (windows.Handle, error) {
	userName, err := windows.UTF16PtrFromString(account)
	if err != nil {
		return 0, err
	}
	var serverName *uint16
	if domain != "" {
		if serverName, err = windows.UTF16PtrFromString(domain); err != nil {
			return 0, err
		}
	}
	info := sessionsProfileInfo{Size: uint32(unsafe.Sizeof(sessionsProfileInfo{})), Flags: 1, UserName: userName, ServerName: serverName}
	result, _, callErr := syscall.SyscallN(procSessionsLoadUserProfile.Addr(), uintptr(token), uintptr(unsafe.Pointer(&info)))
	if result == 0 {
		if callErr != syscall.Errno(0) {
			return 0, callErr
		}
		return 0, windows.ERROR_GEN_FAILURE
	}
	return info.Profile, nil
}

func unloadSessionsProfileKey(token windows.Token, key windows.Handle) error {
	result, _, callErr := syscall.SyscallN(procSessionsUnloadUserProfile.Addr(), uintptr(token), uintptr(key))
	if result != 0 {
		return nil
	}
	if callErr != syscall.Errno(0) {
		return callErr
	}
	return windows.ERROR_GEN_FAILURE
}

func sessionsRegOpenKey(name string, access uint32) (windows.Handle, error) {
	sub, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	var key windows.Handle
	result, _, callErr := syscall.SyscallN(procSessionsRegOpenKeyEx.Addr(), uintptr(windows.HKEY_USERS), uintptr(unsafe.Pointer(sub)), 0, uintptr(access), uintptr(unsafe.Pointer(&key)))
	if result != 0 {
		if callErr != syscall.Errno(0) {
			return 0, callErr
		}
		return 0, windows.ERROR_GEN_FAILURE
	}
	return key, nil
}

func sessionsKeyExists(name string) bool {
	key, err := sessionsRegOpenKey(name, windows.KEY_READ)
	if err != nil {
		return false
	}
	_ = windows.CloseHandle(key)
	return true
}

func sessionsProfileLoaded(owner string) bool {
	return sessionsKeyExists(owner) || sessionsKeyExists(owner+"_Classes")
}

// unloadLeakedSessionsProfile unloads the profile reference StartSessions left behind (its breakaway
// child loads the profile and the service deliberately never unloads it). UnloadUserProfile consumes
// the load handle it is given, so each attempt uses a fresh handle: a newly opened HKU\<owner> key, then
// a fresh load. Failures are logged, not fatal: the sessions assertions already passed, and the
// qualification cleanup stays the strict check that the throwaway profile is gone.
func unloadLeakedSessionsProfile(t *testing.T, token windows.Token, account, domain, owner string) {
	t.Helper()
	restore, err := enableSessionsPrivileges()
	if err != nil {
		t.Logf("S4U-DIAG enable privileges to unload the sessions profile: %v", err)
		return
	}
	defer func() { _ = restore() }()
	deadline := time.Now().Add(30 * time.Second)
	for attempt := 0; attempt < 8; attempt++ {
		if !sessionsProfileLoaded(owner) {
			t.Logf("S4U-DIAG sessions profile unloaded after %d attempts", attempt)
			return
		}
		if key, openErr := sessionsRegOpenKey(owner, windows.KEY_ALL_ACCESS); openErr == nil {
			err := unloadSessionsProfileKey(token, key)
			t.Logf("S4U-DIAG unload via opened HKU key attempt %d: err=%v loaded=%v", attempt, err, sessionsProfileLoaded(owner))
			if !sessionsProfileLoaded(owner) {
				return
			}
		} else {
			t.Logf("S4U-DIAG open HKU key attempt %d: %v", attempt, openErr)
		}
		if key, loadErr := loadSessionsProfile(token, account, domain); loadErr == nil {
			err := unloadSessionsProfileKey(token, key)
			t.Logf("S4U-DIAG unload via fresh load attempt %d: err=%v loaded=%v", attempt, err, sessionsProfileLoaded(owner))
			if !sessionsProfileLoaded(owner) {
				return
			}
		} else {
			t.Logf("S4U-DIAG fresh load attempt %d: %v", attempt, loadErr)
		}
		if time.Now().After(deadline) {
			break
		}
		//paperboat:allow-source-policy sleep owner=windows-service reason=bounded-user-profile-unload-retry
		time.Sleep(500 * time.Millisecond)
	}
	if sessionsProfileLoaded(owner) {
		t.Logf("S4U-DIAG owner profile still loaded after compensation attempts; the qualification cleanup will report it")
	}
}

// adjustSessionsPrivileges mirrors service.adjustTokenPrivileges: AdjustTokenPrivileges reports success
// for absent privileges, so ERROR_NOT_ALL_ASSIGNED in the last-error value is authoritative.
func adjustSessionsPrivileges(token windows.Token, disableAll bool, privileges *windows.Tokenprivileges) error {
	var disable uintptr
	if disableAll {
		disable = 1
	}
	result, _, callErr := syscall.SyscallN(procSessionsAdjustTokenPrivileges.Addr(), uintptr(token), disable, uintptr(unsafe.Pointer(privileges)), 0, 0, 0)
	if result == 0 {
		if callErr != syscall.Errno(0) {
			return callErr
		}
		return windows.ERROR_GEN_FAILURE
	}
	if callErr == windows.ERROR_NOT_ALL_ASSIGNED {
		return windows.ERROR_NOT_ALL_ASSIGNED
	}
	return nil
}

// enableSessionsPrivileges mirrors service.enableOwnerLaunchPrivileges on this thread: impersonate self,
// enable the launch privileges LoadUserProfile/UnloadUserProfile need, restore on cleanup.
func enableSessionsPrivileges() (cleanup func() error, resultErr error) {
	runtime.LockOSThread()
	if err := windows.ImpersonateSelf(windows.SecurityImpersonation); err != nil {
		runtime.UnlockOSThread()
		return nil, err
	}
	cleanup = func() error {
		if err := windows.RevertToSelf(); err != nil {
			return err
		}
		runtime.UnlockOSThread()
		return nil
	}
	var token windows.Token
	if err := windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_QUERY|windows.TOKEN_ADJUST_PRIVILEGES, false, &token); err != nil {
		return nil, errors.Join(err, cleanup())
	}
	defer func() { resultErr = errors.Join(resultErr, token.Close()) }()
	names := []string{"SeTcbPrivilege", "SeAssignPrimaryTokenPrivilege", "SeIncreaseQuotaPrivilege", "SeBackupPrivilege", "SeRestorePrivilege"}
	bytes := make([]byte, unsafe.Sizeof(windows.Tokenprivileges{})+uintptr(len(names)-1)*unsafe.Sizeof(windows.LUIDAndAttributes{}))
	privileges := (*windows.Tokenprivileges)(unsafe.Pointer(&bytes[0]))
	privileges.PrivilegeCount = uint32(len(names))
	for index, name := range names {
		name16, err := windows.UTF16PtrFromString(name)
		if err != nil {
			return nil, errors.Join(err, cleanup())
		}
		if err := windows.LookupPrivilegeValue(nil, name16, &privileges.AllPrivileges()[index].Luid); err != nil {
			return nil, errors.Join(err, cleanup())
		}
		privileges.AllPrivileges()[index].Attributes = windows.SE_PRIVILEGE_ENABLED
	}
	if err := adjustSessionsPrivileges(token, false, privileges); err != nil {
		return nil, errors.Join(err, cleanup())
	}
	return cleanup, nil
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
