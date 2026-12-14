//go:build windows && paperboat_native_e2e

package service

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The Windows logged-out launch gate, run by tools/windows-s4u-qualification.ps1 on a GitHub Windows runner as LocalSystem
// (a scheduled task) with a throwaway local user that has no session. Nothing else sets these flags.
var (
	s4uOwnerSIDFlag = flag.String("s4u-owner-sid", "", "SID of the throwaway owner that has no session")
	s4uReportFlag   = flag.String("s4u-report", "", "absolute path the launch report is written to")
	// The directory the owner prepared with TestNativeS4UPrepareOwner (unelevated, after a password logon) before the launch.
	s4uFixturesFlag = flag.String("s4u-fixtures", "", "absolute directory of the fixtures the owner prepared")
)

const (
	s4uChildEnvironment = "PAPERBOAT_S4U_CHILD"
	s4uReportPrefix     = "S4U-CHILD-REPORT "
	s4uServiceOnlyEnv   = "PB_ONLY_IN_THE_SERVICE"
	localSystemSID      = "S-1-5-18"
)

// s4uChildReport is what the child says about itself, read from its own token and environment, and what it could do as the owner:
// Checks maps each check of s4uChildChecks to its failure text ("" = passed).
type s4uChildReport struct {
	UserSID             string            `json:"user_sid"`
	Elevated            bool              `json:"elevated"`
	UserName            string            `json:"username"`
	UserProfile         string            `json:"userprofile"`
	ProfileExists       bool              `json:"profile_exists"`
	AppData             string            `json:"appdata"`
	LocalAppData        string            `json:"localappdata"`
	Marker              string            `json:"marker"`
	ServiceOnlyVariable string            `json:"service_only_variable"`
	DescendantPID       uint32            `json:"descendant_pid"`
	Checks              map[string]string `json:"checks"`
}

type s4uLaunchReport struct {
	OwnerSID         string         `json:"owner_sid"`
	ServiceUserSID   string         `json:"service_user_sid"`
	OwnerHadSession  bool           `json:"owner_had_session"`
	TokenSession     uint32         `json:"token_session"`
	ProfileLoaded    bool           `json:"profile_loaded"`
	ChildPID         uint32         `json:"child_pid"`
	ChildExitCode    int            `json:"child_exit_code"`
	ChildReport      s4uChildReport `json:"child"`
	ChildRanAsSystem bool           `json:"child_ran_as_system"`
}

// TestNativeS4ULaunchWithoutOwnerSession proves the production launch path with nobody signed in as the owner: the LocalSystem service
// (here a LocalSystem process) gets an S4U token for exactly the owner's SID through enrolledSessionToken, and StartUserChild starts a
// child that runs as that user, with that user's loaded profile and environment, and nothing of LocalSystem's. It is also the child:
// StartUserChild starts this binary with PAPERBOAT_S4U_CHILD=1, which only reports the child's own identity.
func TestNativeS4ULaunchWithoutOwnerSession(t *testing.T) {
	switch os.Getenv(s4uChildEnvironment) {
	case "":
	case s4uDescendantMarker:
		time.Sleep(10 * time.Minute) // the child's descendant: only the job's end may stop it
		return
	default:
		reportS4UChild(t)
		return
	}
	owner, reportPath, fixtures := *s4uOwnerSIDFlag, *s4uReportFlag, *s4uFixturesFlag
	if !validServiceSID(owner) || !filepath.IsAbs(reportPath) || !filepath.IsAbs(fixtures) {
		t.Fatal("-s4u-owner-sid, an absolute -s4u-report and an absolute -s4u-fixtures are required")
	}
	self, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || self.User.Sid.String() != localSystemSID {
		t.Fatalf("the launch gate must run as LocalSystem like the Paperboat service: %v", err)
	}
	record := s4uLaunchReport{OwnerSID: owner, ServiceUserSID: self.User.Sid.String(), OwnerHadSession: ownerHasWTSSession(t, owner)}
	if record.OwnerHadSession {
		t.Fatalf("owner %s has a session: the logged-out path would not run", owner)
	}
	t.Setenv(s4uServiceOnlyEnv, "1")

	// enrolledSessionToken with no session: an S4U token for exactly the owner and a loaded profile, no WTS session id.
	restore, err := enableOwnerLaunchPrivileges()
	if err != nil {
		t.Fatalf("enable launch privileges: %v", err)
	}
	token, session, profile, err := enrolledSessionToken(owner)
	if err != nil {
		_ = restore()
		t.Fatalf("enrolledSessionToken without a session: %v", err)
	}
	record.TokenSession, record.ProfileLoaded = session, profile != nil
	validateErr := validateOwnerToken(token, owner)
	closeErr := token.Close()
	if profile != nil {
		closeErr = errors.Join(closeErr, profile.Close())
	}
	if err := errors.Join(validateErr, closeErr, restore()); err != nil {
		t.Fatalf("S4U token is not the owner's, or cleanup failed: %v", err)
	}
	if record.TokenSession != ^uint32(0) || !record.ProfileLoaded {
		t.Fatalf("with no session the token must be S4U (session %d) with a loaded profile (%v)", record.TokenSession, record.ProfileLoaded)
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	protectedBinary := publishProtectedS4UServiceBinary(t, executable, filepath.Join(filepath.Dir(reportPath), "protected"))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("start the network fixture: %v", err)
	}
	defer listener.Close()
	accepted := make(chan error, 1)
	go func() {
		connection, acceptErr := listener.Accept()
		if acceptErr == nil {
			acceptErr = connection.Close()
		}
		accepted <- acceptErr
	}()
	child, err := StartUserChild(UserChildSpec{
		Executable: executable,
		Arguments:  []string{"-test.run=^TestNativeS4ULaunchWithoutOwnerSession$", "-test.v", "-test.count=1"},
		UserSID:    owner,
		Environment: map[string]string{
			s4uChildEnvironment: "1", s4uFixturesEnv: fixtures, s4uNetworkEnv: listener.Addr().String(), s4uProtectedEnv: protectedBinary,
		},
		CaptureStdout: 1 << 20,
	})
	if err != nil {
		t.Fatalf("StartUserChild without an owner session: %v", err)
	}
	record.ChildPID = child.PID()
	select {
	case <-child.Done():
	case <-time.After(2 * time.Minute):
		_ = child.Stop(context.Background())
		t.Fatal("the S4U child did not exit")
	}
	record.ChildExitCode = child.ExitCode()
	output, outputErr := child.Output()
	if outputErr != nil || record.ChildExitCode != 0 {
		_ = child.Stop(context.Background())
		t.Fatalf("S4U child exited %d (output: %v):\n%s", record.ChildExitCode, outputErr, output)
	}
	_, report, found := strings.Cut(string(output), s4uReportPrefix)
	if !found {
		_ = child.Stop(context.Background())
		t.Fatalf("the S4U child printed no report:\n%s", output)
	}
	line, _, _ := strings.Cut(report, "\n")
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &record.ChildReport); err != nil {
		_ = child.Stop(context.Background())
		t.Fatalf("decode the S4U child report: %v", err)
	}
	// The child's descendant outlives the child; the job ends it when the service releases the child, and nothing else does.
	descendant := record.ChildReport.DescendantPID
	if descendant == 0 || !s4uProcessRunning(descendant) {
		_ = child.Stop(context.Background())
		t.Fatalf("the child's descendant %d is not running while the job is held", descendant)
	}
	if err := child.Stop(context.Background()); err != nil {
		t.Fatalf("release the S4U child: %v", err)
	}
	if err := waitS4UProcessExit(descendant, 15*time.Second); err != nil {
		t.Fatalf("the job did not end the child's descendant: %v", err)
	}
	assertS4UChild(t, owner, record.ChildReport)
	if err := <-accepted; err != nil {
		t.Fatalf("accept the child's network probe: %v", err)
	}
	record.ChildRanAsSystem = record.ChildReport.UserSID == localSystemSID

	body, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reportPath, body, 0o600); err != nil {
		t.Fatalf("write the launch report: %v", err)
	}
}

func assertS4UChild(t *testing.T, owner string, child s4uChildReport) {
	t.Helper()
	sid, err := windows.StringToSid(owner)
	if err != nil {
		t.Fatal(err)
	}
	account, _, _, err := sid.LookupAccount("")
	if err != nil {
		t.Fatalf("resolve the owner account: %v", err)
	}
	if child.UserSID != owner || child.UserSID == localSystemSID {
		t.Fatalf("the child runs as %s, want exactly the owner %s and nothing as SYSTEM", child.UserSID, owner)
	}
	if child.Elevated {
		t.Fatal("the owner child is elevated")
	}
	profile := strings.ToLower(child.UserProfile)
	if !filepath.IsAbs(child.UserProfile) || !child.ProfileExists || strings.Contains(profile, "systemprofile") || strings.Contains(profile, "serviceprofiles") {
		t.Fatalf("the child's profile is not the owner's loaded profile: %+v", child)
	}
	if !strings.EqualFold(child.UserName, account) || !strings.EqualFold(filepath.Base(child.UserProfile), account) {
		t.Fatalf("the child's USERNAME %q and profile %q do not name the owner %q", child.UserName, child.UserProfile, account)
	}
	for _, path := range []string{child.AppData, child.LocalAppData} {
		if !strings.HasPrefix(strings.ToLower(path), profile+`\`) {
			t.Fatalf("%q is outside the owner's profile %q", path, child.UserProfile)
		}
	}
	if child.Marker != "1" || child.ServiceOnlyVariable != "" {
		t.Fatalf("the child's environment is not the profile plus the service's overrides: %+v", child)
	}
	for _, name := range s4uCheckNames {
		failure, ran := child.Checks[name]
		switch {
		case !ran:
			t.Errorf("the child did not run check %s", name)
		case failure != "":
			t.Errorf("logged-out S4U check %s failed: %s", name, failure)
		}
	}
}

func reportS4UChild(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	profile := os.Getenv("USERPROFILE")
	_, statErr := os.Stat(profile)
	descendant, checks := runS4UChildChecks(os.Getenv(s4uFixturesEnv), os.Getenv(s4uNetworkEnv), os.Getenv(s4uProtectedEnv))
	body, err := json.Marshal(s4uChildReport{
		DescendantPID:       descendant,
		Checks:              checks,
		UserSID:             user.User.Sid.String(),
		Elevated:            windows.GetCurrentProcessToken().IsElevated(),
		UserName:            os.Getenv("USERNAME"),
		UserProfile:         profile,
		ProfileExists:       statErr == nil,
		AppData:             os.Getenv("APPDATA"),
		LocalAppData:        os.Getenv("LOCALAPPDATA"),
		Marker:              os.Getenv(s4uChildEnvironment),
		ServiceOnlyVariable: os.Getenv(s4uServiceOnlyEnv),
	})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("%s%s\n", s4uReportPrefix, body)
}

// ownerHasWTSSession is enrolledSessionToken's own selection: a session in a state it would take whose user token is the owner's.
func ownerHasWTSSession(t *testing.T, owner string) bool {
	t.Helper()
	var sessions *windows.WTS_SESSION_INFO
	var count uint32
	if err := windows.WTSEnumerateSessions(0, 0, 1, &sessions, &count); err != nil {
		t.Fatalf("enumerate WTS sessions: %v", err)
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(sessions)))
	if sessions == nil {
		return false
	}
	for _, candidate := range unsafe.Slice(sessions, int(count)) {
		if sessionPriority(candidate.State) > 2 {
			continue
		}
		var token windows.Token
		if windows.WTSQueryUserToken(candidate.SessionID, &token) != nil {
			continue
		}
		user, err := token.GetTokenUser()
		_ = token.Close()
		if err == nil && user.User.Sid.String() == owner {
			return true
		}
	}
	return false
}
