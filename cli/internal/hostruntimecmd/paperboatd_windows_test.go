//go:build windows

package hostruntimecmd

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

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
