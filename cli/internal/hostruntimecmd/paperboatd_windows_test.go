//go:build windows

package hostruntimecmd

import (
	"strings"
	"testing"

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

func TestWindowsUserDirOpsAreFixed(t *testing.T) {
	p := &windowsPlatform{executable: `C:\pb.exe`}
	if _, err := p.RunUserDir(t.Context(), statedir.Install{SID: "S-1-5-21-1-2-3-1001"}, `..\evil`, nil); err == nil {
		t.Fatal("an unknown user directory operation must be refused")
	}
}
