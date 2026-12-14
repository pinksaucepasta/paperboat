//go:build windows

package hostruntimecmd

import (
	"context"
	"errors"
	"os/user"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

func TestWindowsChildSpecs(t *testing.T) {
	install := statedir.Install{LoginUser: "ana", SID: "S-1-5-21-1-2-3-1001", ControlURL: "https://control.example"}
	exe := `C:\Program Files\Paperboat\bin\pb.exe`
	host := windowsHostChildSpec(exe, install, []byte("enrollment"))
	if strings.Join(host.Arguments, " ") != "daemon __host" || !host.SupervisorPipe || host.Breakaway || string(host.Stdin) != "enrollment" || host.UserSID != install.SID {
		t.Fatalf("host spec = %+v", host)
	}
	sessions := windowsSessionsChildSpec(exe, install)
	if strings.Join(sessions.Arguments, " ") != "daemon __sessions" || !sessions.Breakaway || sessions.SupervisorPipe || sessions.Stdin != nil {
		t.Fatalf("sessions spec = %+v", sessions)
	}
	for _, spec := range []string{host.LogPath, sessions.LogPath} {
		if !strings.HasPrefix(spec, statedir.RootDir()) {
			t.Fatalf("child log %q is not under root\\ (paperboatd must not open paths in user\\)", spec)
		}
	}
	env := windowsChildEnvironment(install)
	if env["PAPERBOAT_LOGIN_USER"] != "ana" || env["PAPERBOAT_CONTROL_URL"] != "https://control.example" || len(env) != 2 {
		t.Fatalf("env = %v", env)
	}
}

// AB3: a `__userdir ensure` child that hangs ends at userDirLimit (as on Unix) instead of blocking startup forever.
func TestWindowsUserDirChildThatHangsEndsAtTheLimit(t *testing.T) {
	limit, child := userDirLimit, userDirChild
	t.Cleanup(func() { userDirLimit, userDirChild = limit, child })
	userDirLimit = 200 * time.Millisecond
	userDirChild = func(_ *windowsPlatform, ctx context.Context, _ statedir.Install, _ []string, _ []byte, _ int, _ string) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	started := time.Now()
	_, err := (&windowsPlatform{}).RunUserDir(context.Background(), statedir.Install{}, "ensure", nil)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 10*time.Second {
		t.Fatalf("RunUserDir = %v after %s; want a deadline at the limit", err, time.Since(started))
	}
}

func TestWindowsUserDirOpsAreFixed(t *testing.T) {
	p := &windowsPlatform{executable: `C:\pb.exe`}
	if _, err := p.RunUserDir(t.Context(), statedir.Install{SID: "S-1-5-21-1-2-3-1001"}, `..\evil`, nil); err == nil {
		t.Fatal("an unknown user directory operation must be refused")
	}
}

// UID is -1 on both sides of a Windows record, so set-user refuses only the account whose SID is already recorded.
func TestSetUserRefusesOnlySameSID(t *testing.T) {
	account, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	platform := &fakePlatform{root: true}
	d := testPaperboatd(t, platform)
	d.writeInstall = func(statedir.Install) error { return nil }
	d.record = statedir.Install{LoginUser: account.Username, UID: -1, GID: -1, SID: account.Uid, Home: account.HomeDir}
	err = d.SetUser(t.Context(), adminapi.SetUserArgs{User: account.Username})
	if !errors.Is(err, errPaperboatdRefused) || !strings.Contains(err.Error(), "already") {
		t.Fatalf("set-user to the recorded account: %v, want the already-the-login-user refusal", err)
	}
	if calls, _, _ := platform.snapshot(); len(calls) != 0 {
		t.Fatalf("the refused set-user ran %q", calls)
	}
	d.record.SID = "S-1-5-21-1-2-3-1001" // another account is recorded: this one is a change
	if err := d.SetUser(t.Context(), adminapi.SetUserArgs{User: account.Username}); err != nil {
		t.Fatalf("set-user to another account: %v", err)
	}
	if got := d.current().SID; got != account.Uid {
		t.Fatalf("recorded SID = %s, want %s", got, account.Uid)
	}
}

type closedApplier struct{ closed *bool }

func (a closedApplier) Apply(context.Context, string) error { return nil }
func (a closedApplier) Close(context.Context) error         { *a.closed = true; return nil }

// win-diff-1 W7: paperboatd's restart after an update (or rollback) starts PaperboatSshd again first, so its service
// process runs the pb.exe now installed instead of the replaced image for good.
func TestWindowsRestartStartsPaperboatSshdOnTheInstalledImageFirst(t *testing.T) {
	var steps []string
	previousExit, previousSSHD := exitProcess, restartSSHD
	t.Cleanup(func() { exitProcess, restartSSHD = previousExit, previousSSHD })
	restartSSHD = func(context.Context) error { steps = append(steps, "sshd"); return nil }
	exitProcess = func(code int) { steps = append(steps, "exit") }
	closed := false
	p := &windowsPlatform{log: &strings.Builder{}, keepAwake: closedApplier{&closed}}
	if err := p.Restart(t.Context()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(steps, ",") != "sshd,exit" || !closed {
		t.Fatalf("steps = %v, keep-awake closed = %v", steps, closed)
	}
}
