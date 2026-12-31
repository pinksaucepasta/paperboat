//go:build windows

package service

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func TestUserChildEnvironmentHasNoServiceVariables(t *testing.T) {
	// The service process's own environment (LocalSystem) is never an input: only the user's profile block and the
	// fixed overrides are. A variable only the service has must therefore be absent.
	t.Setenv("PB_ONLY_IN_THE_SERVICE", "1")
	profile := []string{`USERPROFILE=C:\Users\ana`, `PATH=C:\Windows\system32;C:\Users\ana\bin`, `=C:=C:\`, `PAPERBOAT_STATE_DIR=C:\x`, `paperboat_supervised=1`, `PAPERBOAT_CONTROL_URL=https://evil.test`, `TEMP=C:\Users\ana\AppData\Local\Temp`}
	env, err := UserChildEnvironment(profile, map[string]string{"PAPERBOAT_CONTROL_URL": "https://example.test", "PAPERBOAT_LOGIN_USER": "ana"})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(env, "\n")
	for _, absent := range []string{"PB_ONLY_IN_THE_SERVICE", "PAPERBOAT_STATE_DIR", "PAPERBOAT_SUPERVISED", "evil.test"} {
		if strings.Contains(joined, absent) {
			t.Fatalf("environment contains %q:\n%s", absent, joined)
		}
	}
	for _, entry := range env {
		if strings.HasPrefix(entry, "=") {
			t.Fatalf("environment contains a drive entry %q", entry)
		}
	}
	for _, present := range []string{`USERPROFILE=C:\Users\ana`, "PAPERBOAT_CONTROL_URL=https://example.test", "PAPERBOAT_LOGIN_USER=ana", `TEMP=C:\Users\ana\AppData\Local\Temp`} {
		if !strings.Contains(joined, present) {
			t.Fatalf("environment lacks %q:\n%s", present, joined)
		}
	}
}

func TestUserChildEnvironmentRefusesLocalSystemProfile(t *testing.T) {
	for _, profile := range [][]string{
		{`USERPROFILE=C:\Windows\system32\config\systemprofile`},
		{`USERPROFILE=C:\Windows\ServiceProfiles\LocalService`},
		{`PATH=C:\Windows`},
	} {
		if _, err := UserChildEnvironment(profile, nil); !errors.Is(err, ErrUserChildEnvironment) {
			t.Fatalf("profile %v: err = %v, want ErrUserChildEnvironment", profile, err)
		}
	}
}

func TestUserChildEnvironmentRefusesBadOverride(t *testing.T) {
	profile := []string{`USERPROFILE=C:\Users\ana`}
	for _, overrides := range []map[string]string{{"A=B": "x"}, {"OK": "line\nbreak"}, {"": "x"}} {
		if _, err := UserChildEnvironment(profile, overrides); !errors.Is(err, ErrUserChildEnvironment) {
			t.Fatalf("overrides %v: err = %v", overrides, err)
		}
	}
}

func TestSessionsChildBreaksAwayFromTheServiceJob(t *testing.T) {
	if userChildCreationFlags(true)&windows.CREATE_BREAKAWAY_FROM_JOB == 0 {
		t.Fatal("the sessions child must be created with CREATE_BREAKAWAY_FROM_JOB")
	}
	if userChildCreationFlags(false)&windows.CREATE_BREAKAWAY_FROM_JOB != 0 {
		t.Fatal("the host child must stay in its kill-on-close job")
	}
	for _, breakaway := range []bool{true, false} {
		flags := userChildCreationFlags(breakaway)
		if flags&windows.CREATE_SUSPENDED == 0 || flags&windows.CREATE_NO_WINDOW == 0 || flags&windows.CREATE_UNICODE_ENVIRONMENT == 0 || flags&windows.EXTENDED_STARTUPINFO_PRESENT == 0 {
			t.Fatalf("flags %#x miss a required bit", flags)
		}
	}
}

func TestEnvironmentBlockIsDoubleNulTerminated(t *testing.T) {
	block, err := environmentBlock([]string{"A=1", "B=2"})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(block); n < 2 || block[n-1] != 0 || block[n-2] != 0 {
		t.Fatalf("block not double-NUL terminated: %v", block)
	}
	if _, err := environmentBlock([]string{"A=\x00"}); err == nil {
		t.Fatal("NUL inside an entry must be refused")
	}
}

func TestUserChildSpecRefusesBreakawayWithPipes(t *testing.T) {
	base := UserChildSpec{Executable: `C:\Program Files\Paperboat\bin\pb.exe`, Arguments: []string{"daemon", "__sessions"}, UserSID: "S-1-5-21-1-2-3-1001", Breakaway: true}
	if err := validUserChildSpec(base); err != nil {
		t.Fatalf("sessions spec refused: %v", err)
	}
	withPipe := base
	withPipe.SupervisorPipe = true
	if err := validUserChildSpec(withPipe); err == nil {
		t.Fatal("a broken-away child must not hold the supervisor pipe (it would never see EOF)")
	}
	relative := base
	relative.Executable = `pb.exe`
	if err := validUserChildSpec(relative); err == nil {
		t.Fatal("a relative executable must be refused")
	}
}

func TestSupervisorPipeOnlySystemOpensByName(t *testing.T) {
	if supervisorPipeSDDL != "D:P(A;;GA;;;SY)" {
		t.Fatalf("supervisor pipe DACL = %q", supervisorPipeSDDL)
	}
	a, err := supervisorPipeName()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := supervisorPipeName()
	if a == b || !strings.HasPrefix(a, `\\.\pipe\paperboat-supervisor-`) {
		t.Fatalf("pipe names %q %q", a, b)
	}
}

// The host child reads its pipe end for EOF while it writes "ready" (daemoncmd runSupervisorPipe). Fresh Windows
// installs 2026-12-14: on a synchronous child end that write waited behind the read, and paperboatd never saw ready.
func TestSupervisorPipeCarriesReadyWhileTheChildReads(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	// Production admits only SYSTEM (paperboatd); the test opens the child end as its own account.
	server, childHandle, err := newSupervisorPipe(supervisorPipeSDDL + "(A;;GA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	pipe, err := winio.NewOpenFile(server)
	if err != nil {
		t.Fatal(err)
	}
	child := &UserChild{pipe: pipe, ready: make(chan struct{})}
	go child.readSupervisor()
	end := os.NewFile(uintptr(childHandle), "supervisor-child") // as daemoncmd supervisorPipe takes it
	read := make(chan error, 1)
	go func() { _, err := io.Copy(io.Discard, end); read <- err }()
	time.Sleep(100 * time.Millisecond) // the child's read is now pending
	wrote := make(chan error, 1)
	go func() { _, err := io.WriteString(end, "ready\n"); wrote <- err }()
	select {
	case <-child.Ready():
	case <-time.After(5 * time.Second):
		t.Fatal(`paperboatd never saw "ready": the write waited behind the child's pending read`)
	}
	if err := <-wrote; err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() { child.closePipe(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("closing the pipe blocked behind paperboatd's pending read")
	}
	select {
	case <-read:
	case <-time.After(5 * time.Second):
		t.Fatal("the child did not see paperboatd close the pipe")
	}
	_ = end.Close()
}

// The profile loaded for a released child (the sessions child) goes when the child ends, not with paperboatd.
func TestReleasedChildsProfileGoesWithTheChild(t *testing.T) {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &token); err != nil {
		t.Fatal(err)
	}
	open := func() bool {
		var flags uint32
		return windows.GetHandleInformation(windows.Handle(token), &flags) == nil
	}
	child := &UserChild{done: make(chan struct{}), profile: &loadedOwnerProfile{token: token}}
	if err := child.Release(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if !open() {
		t.Fatal("the profile was unloaded under the running child")
	}
	close(child.done)
	for deadline := time.Now().Add(5 * time.Second); open(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the profile stayed loaded after the child ended")
		}
	}
}
